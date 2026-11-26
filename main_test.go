package main

import (
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
)

func TestPluginRegistration(t *testing.T) {
	reg := pluginRegistration()
	if reg.Metadata.Name != "Codex Auto Reset" {
		t.Fatalf("name = %q", reg.Metadata.Name)
	}
	if reg.Capabilities.ManagementAPI != true {
		t.Fatalf("management API not enabled")
	}
	if reg.SchemaVersion == 0 {
		t.Fatalf("schema version unset")
	}
}

func TestManagementRegistrationResponse_HasExpectedRoutes(t *testing.T) {
	resp := managementRegistrationResponse()
	if len(resp.Routes) < 8 {
		t.Fatalf("expected >=8 routes, got %d", len(resp.Routes))
	}
	if len(resp.Resources) != 1 {
		t.Fatalf("expected 1 resource, got %d", len(resp.Resources))
	}
	if resp.Resources[0].Path != "/status" {
		t.Fatalf("resource path = %q", resp.Resources[0].Path)
	}
}

func TestHandleMethod_UnknownReturnsError(t *testing.T) {
	// configurePlugin requires host callbacks; skip wiring and just check unknown method.
	raw, err := handleMethod("totally.unknown", nil)
	if err != nil {
		t.Fatalf("unknown method should not return Go error: %v", err)
	}
	if len(raw) == 0 {
		t.Fatalf("expected envelope body")
	}
	// Body should contain the error code.
	body := string(raw)
	if !contains(body, "unknown_method") {
		t.Fatalf("body missing error code: %s", body)
	}
}

func contains(s, sub string) bool {
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			return true
		}
	}
	return false
}

// TestBackfillResetHistory_NoDuplicateForSameReset verifies the backfill does
// not append a second record when the SAME reset already exists in history
// with a nanosecond-different timestamp (history from pendingHistory uses one
// time.Now() reading; the log entry uses another).
func TestBackfillResetHistory_NoDuplicateForSameReset(t *testing.T) {
	authID := "acct-1"
	ts1 := time.Date(2026, 9, 20, 1, 6, 22, 123456789, time.UTC) // history record
	ts2 := time.Date(2026, 9, 20, 1, 6, 22, 987654321, time.UTC) // log entry (same second, different ns)
	state := &PluginState{
		ResetHistory: []ResetRecord{{
			Timestamp: ts1, AuthID: authID, CreditID: "credit-A", Success: true,
			PreWeeklyPct: 0, PostWeeklyPct: 100, PreCredits: 3, PostCredits: 2,
		}},
		Logs: []LogEntry{{
			Timestamp: ts2, Level: "info", Scope: authID, State: StateDONE,
			Message: "reset verified OK: credits 3→2, weekly 0%→100%, target credit-A consumed",
			Details: map[string]any{
				"credit_id": "credit-A", "pre_credits": 3.0, "post_credits": 2.0,
				"pre_weekly_pct": 0.0, "post_weekly_pct": 100.0,
			},
		}},
	}
	backfillResetHistoryFromLogs(state)
	if len(state.ResetHistory) != 1 {
		t.Fatalf("expected 1 record after backfill, got %d (duplicate appended)", len(state.ResetHistory))
	}
}

// TestBackfillResetHistory_CollapsesExistingDuplicates verifies records that
// were duplicated by the old nanosecond-dedup bug get collapsed on load.
func TestBackfillResetHistory_CollapsesExistingDuplicates(t *testing.T) {
	base := time.Date(2026, 9, 20, 1, 6, 22, 0, time.UTC)
	state := &PluginState{
		ResetHistory: []ResetRecord{
			{Timestamp: base.Add(100 * time.Nanosecond), AuthID: "a", CreditID: "c1", Success: true, PostWeeklyPct: 100},
			{Timestamp: base.Add(900 * time.Nanosecond), AuthID: "a", CreditID: "c1", Success: true, PostWeeklyPct: 100},
		},
	}
	backfillResetHistoryFromLogs(state)
	if len(state.ResetHistory) != 1 {
		t.Fatalf("expected duplicates collapsed to 1, got %d", len(state.ResetHistory))
	}
}

// TestBackfillResetHistory_StillBackfillsOldLogs verifies genuine old resets
// (history empty, logs present) are still backfilled exactly once.
func TestBackfillResetHistory_StillBackfillsOldLogs(t *testing.T) {
	ts := time.Date(2026, 7, 31, 22, 16, 35, 0, time.UTC)
	state := &PluginState{
		Logs: []LogEntry{{
			Timestamp: ts, Level: "info", Scope: "old-acct", State: StateDONE,
			Message: "reset verified OK: credits 2→1, weekly 91%→100%, target x consumed",
			Details: map[string]any{
				"credit_id": "x", "pre_credits": 2.0, "post_credits": 1.0,
				"pre_weekly_pct": 91.0, "post_weekly_pct": 100.0,
			},
		}},
	}
	backfillResetHistoryFromLogs(state)
	if len(state.ResetHistory) != 1 || !state.ResetHistory[0].Success {
		t.Fatalf("expected 1 backfilled success, got %+v", state.ResetHistory)
	}
}

// TestResolveStatePath_Precedence verifies the durability ladder: explicit
// absolute state_dir wins, then the auth-dir-derived location (what makes
// state survive container recreates), then the legacy user-config default.
// Relative/empty overrides and unusable auth paths must fall through.
// Paths are built platform-neutrally (tests run on Windows and Linux).
func TestResolveStatePath_Precedence(t *testing.T) {
	tmp := t.TempDir()
	explicit := filepath.Join(tmp, "persist")
	authDir := filepath.Join(tmp, "auths")
	entries := []pluginapi.HostAuthFileEntry{
		{AuthIndex: "runtime-only"}, // no Path — skipped
		{AuthIndex: "codex-1", Path: filepath.Join(authDir, "codex-1.json")},
	}
	derived := filepath.Join(authDir, "plugin-state", "codex-auto-reset", "state.json")
	cases := []struct {
		name     string
		stateDir string
		entries  []pluginapi.HostAuthFileEntry
		want     string
	}{
		{"explicit wins", explicit, entries, filepath.Join(explicit, "state.json")},
		{"explicit trimmed", "  " + explicit + "  ", entries, filepath.Join(explicit, "state.json")},
		{"relative override ignored", "relative", entries, derived},
		{"auth dir derived", "", entries, derived},
		{"relative auth path ignored", "", []pluginapi.HostAuthFileEntry{{Path: "auths/codex-1.json"}}, defaultStatePath()},
		{"no auth entries falls back", "", nil, defaultStatePath()},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := resolveStatePath(tc.stateDir, tc.entries)
			if got != tc.want {
				t.Fatalf("resolveStatePath(%q, ...) = %q, want %q", tc.stateDir, got, tc.want)
			}
		})
	}
}

// TestResolveStatePath_PlacesStateUnderAuthDir documents the container case
// that motivated the auth-dir anchor: state lands under the auth dir (the
// tree operators volume-mount), not the ephemeral user-config dir.
func TestResolveStatePath_PlacesStateUnderAuthDir(t *testing.T) {
	authDir := t.TempDir()
	entries := []pluginapi.HostAuthFileEntry{
		{AuthIndex: "a", Path: filepath.Join(authDir, "codex-team.json")},
	}
	got := resolveStatePath("", entries)
	want := filepath.Join(authDir, "plugin-state", "codex-auto-reset", "state.json")
	if got != want {
		t.Fatalf("state not under auth dir: got %q want %q", got, want)
	}
}

func TestManagementResponseHeaders_HTMLIsUncacheable(t *testing.T) {
	h := managementResponseHeaders("text/html; charset=utf-8")
	if got := h.Get("Cache-Control"); !strings.Contains(got, "no-store") {
		t.Fatalf("Cache-Control = %q, want no-store", got)
	}
	if h.Get("Pragma") != "no-cache" {
		t.Fatalf("Pragma = %q", h.Get("Pragma"))
	}
	jsonHeaders := managementResponseHeaders("application/json")
	if got := jsonHeaders.Get("Cache-Control"); got != "" {
		t.Fatalf("JSON responses should not carry HTML cache directives, got %q", got)
	}
}

func TestAfterVerifiedReset_ClearsCoreCooldownOnlyAfterSuccess(t *testing.T) {
	oldFn := resetRoutingCooldown
	t.Cleanup(func() { resetRoutingCooldown = oldFn })

	var calls []string
	resetRoutingCooldown = func(authID string) (pluginapi.HostRoutingResetCooldownResponse, error) {
		calls = append(calls, authID)
		return pluginapi.HostRoutingResetCooldownResponse{AuthIndex: authID, Models: []string{"gpt-5"}}, nil
	}

	logs := newLogRing(10)
	afterVerifiedReset(logs, "nil-record", nil)
	afterVerifiedReset(logs, "failed-reset", &ResetRecord{Success: false})
	if len(calls) != 0 {
		t.Fatalf("core cooldown reset called for unverified resets: %v", calls)
	}
	afterVerifiedReset(logs, "verified", &ResetRecord{Success: true})
	if len(calls) != 1 || calls[0] != "verified" {
		t.Fatalf("core cooldown reset calls = %v, want [verified]", calls)
	}
	entries := logs.all()
	if len(entries) != 1 || entries[0].Level != "info" {
		t.Fatalf("expected one info log entry, got %+v", entries)
	}
	if !strings.Contains(entries[0].Message, "1 model") {
		t.Fatalf("log should report cleared models: %q", entries[0].Message)
	}
}

func TestAfterVerifiedReset_LogsWarningWhenHostDoesNotSupportIt(t *testing.T) {
	oldFn := resetRoutingCooldown
	t.Cleanup(func() { resetRoutingCooldown = oldFn })
	resetRoutingCooldown = func(string) (pluginapi.HostRoutingResetCooldownResponse, error) {
		return pluginapi.HostRoutingResetCooldownResponse{}, errors.New("unsupported host callback")
	}

	logs := newLogRing(10)
	afterVerifiedReset(logs, "verified", &ResetRecord{Success: true})
	entries := logs.all()
	if len(entries) != 1 || entries[0].Level != "warn" {
		t.Fatalf("expected one warning log entry, got %+v", entries)
	}
	if !strings.Contains(entries[0].Message, "cooldown") {
		t.Fatalf("warning should mention cooldown: %q", entries[0].Message)
	}
}

func TestStateSyncPersistsFinalRefreshInBurst(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "state.json")
		h := newManagementHandlers(&PluginState{Accounts: map[string]AccountRuntime{}}, path, nil)
		defer h.flushAndClose()
		logs := newLogRing(10)
		now := time.Now()
		resets := map[string]time.Time{"index-a": now.Add(time.Hour), "index-b": now.Add(2 * time.Hour)}
		for _, id := range []string{"index-a", "index-b"} {
			refreshForPersistenceTest(h, logs, id, resets[id])
		}
		persisted := readPersistedState(t, path)
		if _, ok := persisted.Accounts["index-b"]; ok {
			t.Fatal("the second refresh must be coalesced into a trailing write")
		}
		// No other account or lifecycle event should be needed to publish index-b.
		time.Sleep(stateSyncPersistInterval)
		synctest.Wait()
		saved := readPersistedState(t, path)
		for id, want := range resets {
			if got := saved.Accounts[id].LastSnapshot.WeeklyResetAt; !got.Equal(want) {
				t.Errorf("persisted weekly reset for %s = %v, want %v", id, got, want)
			}
		}
	})
}

func TestSettingsSavePublishesAndCancelsPendingRefresh(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "state.json")
		h := newManagementHandlers(&PluginState{Config: DefaultConfig(), Accounts: map[string]AccountRuntime{}}, path, nil)
		defer h.flushAndClose()
		logs := newLogRing(10)
		resetA, resetB := time.Now().Add(time.Hour), time.Now().Add(2*time.Hour)
		refreshForPersistenceTest(h, logs, "index-a", resetA)
		refreshForPersistenceTest(h, logs, "index-b", resetB)
		status, body := h.putSettings([]byte(`{"refresh_interval":"4h","enabled_accounts":[]}`))
		if status != http.StatusOK {
			t.Fatalf("settings save returned %d: %s", status, body)
		}
		saved := readPersistedState(t, path)
		if saved.Config.RefreshInterval != 4*time.Hour || !saved.Accounts["index-b"].LastSnapshot.WeeklyResetAt.Equal(resetB) {
			t.Fatalf("settings save missed the pending refresh or config: %+v", saved)
		}
		assertNoLaterStateWrite(t, path)
	})
}

func TestFailedManagementSavePreservesPendingRefresh(t *testing.T) {
	for _, tc := range []struct {
		method, path, body string
	}{
		{http.MethodPut, "/settings", `{"refresh_interval":"4h","enabled_accounts":[]}`},
		{http.MethodPost, "/import", `{"config":{"refresh_interval":"4h"},"accounts":{"imported":{"auth_id":"imported"}}}`},
	} {
		t.Run(tc.path[1:], func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				path := filepath.Join(t.TempDir(), "state.json")
				cfg := DefaultConfig()
				h := newManagementHandlers(&PluginState{Config: cfg, Accounts: map[string]AccountRuntime{}}, path, nil)
				defer h.flushAndClose()
				logs := newLogRing(10)
				resetB := time.Now().Add(2 * time.Hour)
				refreshForPersistenceTest(h, logs, "index-a", time.Now().Add(time.Hour))
				refreshForPersistenceTest(h, logs, "index-b", resetB)

				if err := os.Mkdir(path+".tmp", 0o700); err != nil {
					t.Fatal(err)
				}
				status, body, _ := h.handle(tc.method, tc.path, nil, []byte(tc.body))
				if status != http.StatusInternalServerError {
					t.Fatalf("write failure returned %d %s, want 500", status, body)
				}
				if err := os.Remove(path + ".tmp"); err != nil {
					t.Fatal(err)
				}

				check := func(stage string, state *PluginState) {
					t.Helper()
					if got := state.Config.RefreshInterval; got != cfg.RefreshInterval {
						t.Errorf("%s refresh interval = %v, want %v", stage, got, cfg.RefreshInterval)
					}
					if got := state.Accounts["index-b"].LastSnapshot.WeeklyResetAt; len(state.Accounts) != 2 || !got.Equal(resetB) {
						t.Errorf("%s accounts = %+v, want the two original observations", stage, state.Accounts)
					}
				}
				_, raw, _ := h.handle(http.MethodGet, "/export", nil, nil)
				live, err := parseState(raw)
				if err != nil {
					t.Fatal(err)
				}
				check("shared state after rejection", live)

				time.Sleep(stateSyncPersistInterval)
				synctest.Wait()
				check("retried write", readPersistedState(t, path))
			})
		})
	}
}

func TestPluginLifecycleFlushesInFlightRefresh(t *testing.T) {
	for _, mode := range []string{"shutdown", "same path", "new path"} {
		t.Run(mode, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				root := t.TempDir()
				path := filepath.Join(root, "state.json")
				h := newManagementHandlers(&PluginState{Config: DefaultConfig(), Accounts: map[string]AccountRuntime{}}, path, nil)
				defer cliproxyPluginShutdown()
				resetB := time.Now().Add(2 * time.Hour)
				client := &gatedRefreshClient{
					metadataClient: persistenceTestClient(resetB),
					entered:        make(chan struct{}),
					release:        make(chan struct{}),
				}
				refreshForPersistenceTest(h, newLogRing(10), "index-a", time.Now().Add(time.Hour))
				w := NewWorker(DefaultConfig(), []string{"index-b"}, func(string) (CodexCredentials, ResetClient, error) {
					return CodexCredentials{}, client, nil
				}, time.Now)
				h.startWorker(w)
				globalHandlers.Store(h)
				<-client.entered

				dir := root
				if mode == "new path" {
					dir = t.TempDir()
				}
				raw, err := json.Marshal(lifecycleRequest{ConfigYAML: []byte("state_dir: " + dir + "\nenabled_accounts: []\n")})
				if err != nil {
					t.Fatal(err)
				}
				finished := make(chan error, 1)
				go func() {
					if mode == "shutdown" {
						cliproxyPluginShutdown()
						finished <- nil
					} else {
						finished <- configurePluginWithMigration(raw, func(string) {}, filepath.Join(root, "absent-legacy.json"))
					}
				}()
				<-w.stopCh
				close(client.release)
				if err := <-finished; err != nil {
					t.Fatal(err)
				}
				saved := readPersistedState(t, path)
				if got := saved.Accounts["index-b"].LastSnapshot.WeeklyResetAt; !got.Equal(resetB) {
					t.Fatalf("persisted weekly reset after %s = %v, want %v", mode, got, resetB)
				}
				if status, _ := h.putSettings([]byte(`{}`)); status != http.StatusServiceUnavailable {
					t.Fatalf("retired handler accepted a settings save: %d", status)
				}
				if mode == "same path" {
					reloaded := globalHandlers.Load()
					reloaded.mu.Lock()
					got := reloaded.state.Accounts["index-b"].LastSnapshot.WeeklyResetAt
					reloaded.mu.Unlock()
					if !got.Equal(resetB) {
						t.Fatalf("reloaded weekly reset = %v, want %v", got, resetB)
					}
				}
				assertNoLaterStateWrite(t, path)
				if mode == "new path" {
					if _, err := os.Stat(filepath.Join(dir, "state.json")); !os.IsNotExist(err) {
						t.Fatalf("old work wrote to the new state path: %v", err)
					}
				}
			})
		})
	}
}

func TestManualTriggersUnavailableDuringWorkerReplacement(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "state.json")
		h := newManagementHandlers(&PluginState{Config: DefaultConfig(), Accounts: map[string]AccountRuntime{}}, path, nil)
		h.OnSettingsChanged = h.restartWorkerFromState
		client := &gatedRefreshClient{
			metadataClient: persistenceTestClient(time.Now().Add(time.Hour)),
			entered:        make(chan struct{}),
			release:        make(chan struct{}),
		}
		w := NewWorker(DefaultConfig(), []string{"index-a"}, func(string) (CodexCredentials, ResetClient, error) {
			return CodexCredentials{}, client, nil
		}, time.Now)
		h.startWorker(w)
		globalHandlers.Store(h)
		defer cliproxyPluginShutdown()
		<-client.entered

		finished := make(chan int, 1)
		go func() {
			status, _ := h.putSettings([]byte(`{"enabled_accounts":[]}`))
			finished <- status
		}()
		<-w.stopCh
		for _, route := range []string{"/check", "/check/all", "/reset"} {
			status, body, _ := h.handle(http.MethodPost, route, nil, []byte(`{"auth_index":"index-a"}`))
			if status != http.StatusServiceUnavailable {
				t.Errorf("%s during replacement = %d %s, want 503", route, status, body)
			}
		}
		close(client.release)
		if status := <-finished; status != http.StatusOK {
			t.Fatalf("settings save returned %d", status)
		}
		if status, _, _ := h.handle(http.MethodPost, "/check/all", nil, nil); status != http.StatusOK {
			t.Errorf("check all after replacement = %d, want 200", status)
		}
	})
}

func persistenceTestClient(reset time.Time) *metadataClient {
	return &metadataClient{usage: Snapshot{
		WeeklyPct: 9, WeeklyResetAt: reset, WeeklyWindowSeconds: 604800, WeeklyObservedAt: time.Now(),
	}}
}

type gatedRefreshClient struct {
	*metadataClient
	entered, release chan struct{}
}

func (c *gatedRefreshClient) GetUsage(creds CodexCredentials) (Snapshot, error) {
	close(c.entered)
	<-c.release
	return c.metadataClient.GetUsage(creds)
}

func refreshForPersistenceTest(h *managementHandlers, logs *logRing, id string, reset time.Time) {
	fsm := NewAccountFSM(id, CodexCredentials{}, DefaultConfig(), persistenceTestClient(reset), time.Now, nil)
	fsm.Step()
	h.syncFSM(logs, id, fsm)
}

func assertNoLaterStateWrite(t *testing.T, path string) {
	t.Helper()
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	time.Sleep(stateSyncPersistInterval)
	synctest.Wait()
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("canceled timer wrote the state file: %v", err)
	}
}

func readPersistedState(t *testing.T, path string) *PluginState {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	saved, err := parseState(raw)
	if err != nil {
		t.Fatal(err)
	}
	return saved
}
