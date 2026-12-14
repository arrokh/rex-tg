# First launch after a macOS upgrade

## Evidence

On macOS 15.8.3 (arm64), four first launches after updates ended in
`CODESIGNING` code 4, **Launch Constraint Violation**, in `_dyld_start`.
The kernel reported a failed launch constraint for the new executable.
The installed job had a managed lightweight code requirement (LWCR).
The new executable passed `codesign --verify` and later started without
any change to its bytes.

The old daemon exited 75. KeepAlive then used the existing job to start
the replacement through the same Homebrew opt path. The path stayed
stable but the executable changed. A valid signature does not guarantee
a match against a previously registered launch constraint. See Apple's
[launch constraint documentation](https://developer.apple.com/documentation/security/applying-launch-environment-and-library-constraints).

## Isolation

Use a disposable job with a unique label, temporary home and synthetic
Go binaries. No bot, credentials or Rex sessions are needed. The first
binary writes a marker and waits for the test to switch the executable.
The replacement writes a second marker and exits successfully. Unload
the job and verify its absence in teardown, even on failure.

Newly bootstrapped test jobs did not automatically receive the same
managed requirement. To make the mismatch reproducible, the test used
Apple's `SpawnConstraint` with the first fixture's code directory hash.
This models a stale identity requirement. macOS did not expose the exact
predicate in the real managed job.

| Change | Registration | First launch of replacement |
| --- | --- | --- |
| Switch opt symlink | No constraint (control) | Started |
| Switch opt symlink | Old fixture identity | Rejected |
| Replace at the same path | Old fixture identity | Rejected |
| Either change | Fresh registration matching replacement | Started |

The failed controls reproduced the same OS exit reason and AMFI error.
The production handoff also ran under a disposable launchd job. It
produced one old marker, one handoff and one new marker. The fresh job
reported one run and exit 0. The production code never supplies, edits
or removes a launch constraint. It registers the original managed plist
again. A custom plist remains under the owner's control.

## Regression tests

`go test ./cmd/rex-tg ./internal/install -run 'Test(UpdatedDaemon|Reload)'`
checks the CLI exit decision, ownership checks and the handoff script
with simulated launchctl responses. The tests do not change live jobs.
The daemon's existing self-update tests cover the safe stopping point.
