package main

import (
	"fmt"
	"testing"
	"time"
)

func TestAutomaticResetUsesExactMinutePolicy(t *testing.T) {
	now := time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name      string
		remaining float64
		until     time.Duration
		short     string
		redeem    bool
	}{
		{"premium A", 25, 72 * time.Hour, "null", true},
		{"premium B", 50, 48 * time.Hour, "null", false},
		{"premium C", 75, 144 * time.Hour, "null", true},
		{"premium 10 percent in a day", 10, 24 * time.Hour, "null", true},
		{"premium 90 percent in six days", 90, 144 * time.Hour, "null", false},
		{"one minute short of equality", 90, 151*time.Hour + 11*time.Minute, "null", false},
		{"equality at 151 hours 12 minutes", 90, 151*time.Hour + 12*time.Minute, "null", true},
		{"one minute past equality", 90, 151*time.Hour + 13*time.Minute, "null", true},
		{"premium full at seven days", 100, 168 * time.Hour, "null", false},
		{"standard with weekly quota used", 90, time.Hour, "valid", true},
		{"standard at full weekly quota", 100, 24 * time.Hour, "valid", false},
		{"unverified short window", 10, 144 * time.Hour, "{}", false},
		{"short window without usage", 10, time.Hour, "missing usage", false},
		{"expired short window", 10, time.Hour, "expired", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			short := tc.short
			switch short {
			case "valid":
				short = fmt.Sprintf(`{"limit_window_seconds":18000,"used_percent":100,"reset_at":%d}`, now.Add(time.Hour).Unix())
			case "missing usage":
				short = fmt.Sprintf(`{"limit_window_seconds":18000,"reset_at":%d}`, now.Add(time.Hour).Unix())
			case "expired":
				short = fmt.Sprintf(`{"limit_window_seconds":18000,"used_percent":90,"reset_at":%d}`, now.Unix())
			}
			raw := fmt.Sprintf(`{"rate_limit":{"primary_window":{"limit_window_seconds":604800,"used_percent":%g,"reset_at":%d},"secondary_window":%s}}`, 100-tc.remaining, now.Add(tc.until).Unix(), short)
			usage, err := parseUsageResponse([]byte(raw), now)
			if err != nil {
				t.Fatal(err)
			}
			client := &metadataClient{fakeClient: fakeClient{
				credits:     map[string]*Credit{"due": {ID: "due", Status: "available", ExpiresAt: now.Add(10 * time.Minute)}},
				consumeResp: ConsumeResponse{Code: ConsumeCodeReset, WindowsReset: 1},
			}, usage: usage}
			cfg := DefaultConfig()
			cfg.TriggerLeadTime = 10 * time.Minute
			fsm := NewAccountFSM("index-a", CodexCredentials{}, cfg, client, func() time.Time { return now }, nil)
			fsm.Step() // Pin the credit in IDLE.
			fsm.Step() // Enter confirmation at the existing expiry trigger.
			fsm.Step() // Confirm the credit and decide using fresh quota.
			fsm.Step() // Consume only if confirmation approved it.
			if got := client.consumeCalls == 1; got != tc.redeem {
				t.Fatalf("automatic redemption = %t, want %t (state %s)", got, tc.redeem, fsm.State())
			}
		})
	}
}

func TestAutomaticResetSkipLeavesCreditAndHistoryUntouched(t *testing.T) {
	now := time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC)
	client := &metadataClient{
		fakeClient: fakeClient{credits: map[string]*Credit{
			"due": {ID: "due", Status: "available", ExpiresAt: now.Add(10 * time.Minute)},
		}, consumeResp: ConsumeResponse{Code: ConsumeCodeReset, WindowsReset: 1}},
		usage: Snapshot{WeeklyPct: 100, GenerationWeeklyRemaining: floatPointer(100), generationSeat: generationSeatStandard},
	}
	cfg := DefaultConfig()
	cfg.TriggerLeadTime = 10 * time.Minute
	state := &PluginState{}
	log := func(_ string, scope string, step State, message string, _ string, _ *time.Time, details map[string]any) {
		state.Logs = append(state.Logs, LogEntry{Timestamp: now, Scope: scope, State: step, Message: message, Details: details})
	}
	fsm := NewAccountFSM("index-a", CodexCredentials{}, cfg, client, func() time.Time { return now }, log)
	fsm.StepAndSettle()
	fsm.StepAndSettle()
	fsm.StepAndSettle()

	backfillResetHistoryFromLogs(state)
	if client.consumeCalls != 0 || len(state.ResetHistory) != 0 || client.credits["due"].Status != "available" {
		t.Fatalf("a policy skip looked like a reset: calls=%d, history=%v", client.consumeCalls, state.ResetHistory)
	}

	fsm.ForceConfirm()
	fsm.Step()
	fsm.Step()
	if client.consumeCalls != 1 || client.consumeIDs[0] != "due" {
		t.Fatalf("manual reset did not consume the skipped credit: %v", client.consumeIDs)
	}
}

type delayedUsageClient struct {
	metadataClient
	clock     *fakeClock
	confirmAt time.Time
}

func (c *delayedUsageClient) GetUsage(creds CodexCredentials) (Snapshot, error) {
	if c.usageCalls == 1 {
		c.clock.t = c.confirmAt
	}
	return c.metadataClient.GetUsage(creds)
}

func TestAutomaticResetDoesNotConsumeCreditThatExpiresDuringConfirmation(t *testing.T) {
	now := time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC)
	expiresAt := now.Add(10 * time.Minute)
	clock := &fakeClock{t: now}
	client := &delayedUsageClient{
		metadataClient: metadataClient{
			fakeClient: fakeClient{credits: map[string]*Credit{
				"due": {ID: "due", Status: "available", ExpiresAt: expiresAt},
			}},
			usage: Snapshot{GenerationWeeklyRemaining: floatPointer(25), generationSeat: generationSeatStandard},
		},
		clock: clock, confirmAt: expiresAt,
	}
	cfg := DefaultConfig()
	cfg.TriggerLeadTime = 10 * time.Minute
	fsm := NewAccountFSM("index-a", CodexCredentials{}, cfg, client, clock.Now, nil)
	drive(t, fsm, clock)
	if fsm.State() != StateDONE || client.consumeCalls != 0 {
		t.Fatalf("expired credit entered redemption: state=%s, calls=%d", fsm.State(), client.consumeCalls)
	}
}
