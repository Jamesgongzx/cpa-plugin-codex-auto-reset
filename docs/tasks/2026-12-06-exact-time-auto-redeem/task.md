# Apply exact-time AutoRedeem decisions

Status: blocked
Owner: ai
Category: tooling
Created: 2026-12-06
Updated: 2026-12-06
Completed: none
<!-- wiki-task-metadata-v1 {"document_id":"9d34884e-6ab1-46dd-a665-dc62db9eb4c6"} -->

## Overview

Use a fresh generation-quota check to decide whether to spend the pinned credit at the existing expiry confirmation. Premium redemption qualifies when quota restored is at least the fraction of a seven-day week by which it postpones the free reset. Compare the exact reset timestamp with confirmation time. A full account has no quota to restore. A Standard account qualifies at expiry below 100% weekly quota. Infer the seat from generation windows. A valid five-hour window identifies Standard. A valid weekly window with the other window explicitly null identifies Premium.

Reuse the existing expiry trigger and consume/verify sequence. The policy has no dependency on model routing, another account's quota, or measured burn rate. Keep manual resets on the explicit operator path. Unknown evidence leaves the automatic credit unspent.

## Decision

- D-001 · Implementation approved. The user said “If equal, redeem” and then “Ok let’s do that exact minute.” Equality qualifies when there is quota to restore. The conversation established A 25%/3 days as redeem, B 50%/2 days as skip, C 75%/6 days as redeem, 10%/1 day as redeem, and 90%/6 days as skip.

## Action items

- A-001 · Implementation. Gate the existing automatic confirmation using fresh seat, remaining quota and precise reset time. Verify the five agreed scenarios, one minute on both sides of equality, full Standard/Premium, unknown evidence, credit pinning and manual behavior with fixtures.
- A-002 · Verification. Review the exact source, run project tests and an isolated no-account smoke against the installed CLIProxyAPI host, then activate with the approved idle guard and rollback. Verify plugin version, live settings and protected model readiness without a real test redemption.

## Delivery

Integrate into AutoReset `main` and verify `origin/main`. Install the reviewed AutoReset artifact on the Mac through the existing CLIProxyAPI restart admission. Preserve current credential and runtime state. The private working area is `.shared/tasks/9d34884e-6ab1-46dd-a665-dc62db9eb4c6/work/`; this record is the retained reader for the unregistered project.

## Documentation impact

- Updated: `README.md` and this task record.

## Verification

- The old implementation failed the exact-minute scenarios and consumed credits for full or unverified seats. The focused policy fixtures, full Go suite, race suite and vet passed with the new gate.
- The independent source review accepted the policy, pinning and retries, manual behavior, and persisted reset history. The first isolated smoke loaded all three plugins with zero accounts and zero provider calls.
- Live activation requires the restart controller to accept the exact AutoReset artifact and its rollback predecessor. Keep the current host, router, account-authorization plugin and service configuration pinned during replacement.

## Activation checkpoint

AutoReset source `8df2abc35e1137c7d6e54e9bd082c4bf95be4ee0` is on `main`. The accepted clean `0.1.18-exact-minute.1` artifact has SHA-256 `8dd7c470dc7cea655e7b6143853ede221d943ce1fc7f34098b6047eef5a3e67f`. Agent Command Center `48cbe30736065ffed99776547fd2fa57cfd6c1cc` accepts the new artifact and its predecessor. Its full suite ran 2,840 tests with 96 skips and no failures. Its live release and remote main were verified.

Three short waits and a separate five-minute wait found no safe restart window. The last wait ended with 10 active operations. The proxy still serves with AutoReset `0.1.17-persist.1` and the 10-minute expiry trigger. No cutover stop was dispatched. The temporary launchd job was removed after it exited.

Resume when the proxy can issue an idle reservation. The sealed package and activation journal are under the home-local `.local/state/cliproxy-upgrades/9d34884e-6ab1-46dd-a665-dc62db9eb4c6/activation` directory. Verify seal `3edb386111b24cb55e61b16adf66c9db838a85395db9c70072384c4deb4b704e`, rerun its read-only preflight in the logged-in macOS domain, and use its one-shot launchd job. Its journal and management readback must prove the new AutoReset version, preserved settings, and a successful text request before moving this task to Done.
