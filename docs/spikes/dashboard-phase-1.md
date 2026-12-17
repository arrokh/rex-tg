# Dashboard Phase 1 verification

Issue: [#146](https://github.com/arrokh/rex-tg/issues/146).
Scope: read-only local metrics, traffic, delivery and network health.
No Phase 2 incidents or Phase 3 exports/comparisons are implemented.

All fixtures are synthetic. No production bot, transcript, pane or state was used.
This records implementation evidence, not a guarantee of defect-free operation.

## Repeatable checks

Use Go 1.27.3 or newer through mise.

```sh
GOMAXPROCS=4 GOFLAGS=-p=1 mise exec -- make check TEST_PARALLEL=1
mise exec -- go vet -tags e2e ./...
mise exec -- make e2e
mise exec -- make core
mise exec -- make build
node --test internal/miniapp/dashboard.test.js
(cd internal/miniapp/third_party/ui-sdk && npm ci && npm run build)
mise exec -- go vet -tags browser ./internal/miniapp
DASHBOARD_ARTIFACTS=/tmp/rex-tg-dashboard-proof \
  mise exec -- go test -tags browser ./internal/miniapp -run '^TestDashboardBrowser$' -v
mise exec -- go test ./internal/metrics -run '^$' \
  -bench BenchmarkDashboardMonth -benchtime=1x
```

The opt-in browser suite requires `agent-browser` and Chromium. It creates one
fresh owned session, uses the real local ticket/HttpOnly session exchange and
authenticated dashboard handler, and closes that session even on failure. Its
only server data is the checked-in fixture. It never contacts Telegram or Rex.
It saves four screenshots and four axe reports outside the source tree.

The visibility and refresh tests use a virtual browser clock and synthetic
visibility/pagehide events. They exercise the production event handlers without
waiting for real minute intervals. The test also verifies expired-session
refresh stops, generic 503 errors, keyboard focus, named agent controls, the
chart's text table, and no horizontal overflow.

## Acceptance traceability

Run the named tests with `mise exec -- go test -race ./internal/<package>
-run '<name>'`, or run the full check above.

| # | Requirement | Evidence |
|---|---|---|
| 1 | Default/custom path, separate migrations and lock/schema failure isolation | `config.TestDashboardConfig` , `metrics.TestStorageWriteHasBoundedSQLiteLockWait`, `TestStorageBoundsDimensionsAndRejectsNewerSchema`, `store.TestMetricsDatabaseIsIndependentOfPendingDelivery`, `daemon.TestDashboardUnavailableDoesNotBlockReply`. The isolation test compares the full delivery schema and preserves pending/dedup rows while metrics is locked or too new. |
| 2 | Persisted Mac zone, travel, override/removal, invalid names and DST | `metrics.TestReportingZoneSurvivesTravelAndDetectionFailure`, `TestOpenStorageZoneAndPermissions`, `TestStorageDailyRollupsUseLocalMidnightAcrossDST`, `TestDashboardRange`, and config validation. Tests cover 23/25-hour days and unchanged `time.Local`. An explicit override can work before system detection succeeds without becoming the saved Mac default. |
| 3 | Fresh/open/restart, idempotent rollup, retention and safe downgrade | `metrics.TestStorageWriteReadAndIdempotency`, `TestStorageMaintenanceRetention`, `TestStorageDailyRollupKeepsVersionAndPollSplits`, and `TestBuildHandoffLateFlushAndRestart`. Receipts survive detail pruning, including the oldest partly retained day. Reopening the delivery API does not load metrics migrations. |
| 4 | 10 initial + 2 retry + 1 fallback = 13 attempts; refusals, 429 and network meanings | `metrics.TestTrafficAndDelivery`, Telegram `TestMetricsRecordAttemptsOutcomesAndLocalRefusalsWithoutLogger`, `TestMetricsRecordFallbackRouteAndSwitch`, `TestMetricOutcomeUsesBoundedTransportAndAPIClassifications`, `TestMetricsHTTPErrorConfirmsConnectivityWithoutConfirmingSend`, and the JS fixture test. Starts and completions are tested across a bucket boundary. |
| 5 | Logical multipart delivery, unknown outcomes, nonblocking telemetry | Store `TestDeliveryMetricsObserveCommittedLogicalSentTransition`, `TestDeliveryMetricsObserveRecoveredUnknownOutcomeOnce`, `TestDeliveryMetricsAreNotEmittedForRolledBackInsert`; daemon `TestSaturatedMetricsQueueCannotBlockOrReplaySend` and unavailable-store test; metrics `TestFullMetricsStorageDropsOnlyTelemetry`. The queue test proves one actual send and no active-hold bypass. SQLite page limiting exercises a full metrics store, not a full shared volume. |
| 6 | CLI, browser and Telegram access; denial/replay/privacy | CLI `TestDashboardStartsDaemonAndUsesOneTimeLocalTicket`; daemon `TestDashboardCommandOpensMiniAppOrExplainsLocalAccess`; Mini App `TestDashboardSummaryRequiresOwnerAndReturnsOneSnapshot`, `TestDashboardLocalTicketShellAndRequestOrigin`, and real-browser test. `metrics.TestStoredAttachmentLabelsAndSyntheticPrivacy` inspects stored JSON. Invalid labels collapse to bounded other categories. Raw backend errors are not exposed. |
| 7 | No added Telegram traffic; refresh lifecycle | `daemon.TestDashboardRefreshDoesNotContactTelegram` uses a fixed Telegram clock and an active hold. The requested command response is covered separately. The browser clock checks at-most-once-per-minute, no overlap, hidden pause, pagehide stop and auth-expiry stop. |
| 8 | Daily summary, honest coverage and measured retention workload | `metrics.TestDailySummaryAgreesWithCommittedBuckets`, `TestReportCoverageAndCrossWindowOutcome`, JS summary/chart tests and real-browser empty/partial/stale/error states. The 30-day benchmark checks exact totals and coverage after reading all 8,640 detail buckets. |
| 9 | Running build A despite changed CLI, B in same bucket, late flush/restart | `metrics.TestBuildHandoffLateFlushAndRestart` changes a synthetic CLI symlink, writes B before late A, reopens SQLite and checks both detail and daily version/configuration splits. Unknown and dev remain separate. `daemon.TestDashboardReadsLocalHistory` checks startup version propagation through the real authenticated API. No live Homebrew upgrade is required or performed. |

The first row's config cases are in `internal/config/config_test.go`; their test
names are listed by `go test ./internal/config -list Dashboard`.

## Measurements

Apple M4 Max, darwin/arm64, Go 1.27.3. One synthetic 30-day history has 8,640
five-minute buckets, seven attempts per bucket, one build and one poll config.
The benchmark excludes setup time and includes SQLite, WAL and SHM in size.

- SQLite plus sidecars: **10,669,800 bytes** (about 10.18 MiB).
- Read plus summary: **46.41 ms** for one measured iteration.
- Query allocations: **31,921,416 bytes**, 233,444 allocations.

These are local fixture measurements, not production capacity guarantees.
More labels and frequent restarts use more space. Two concurrent API reads and
three-second deadlines bound requests. Batch receipts and daily rows live longer
than detail. Retention removes rows; the SQLite file may retain reusable pages.

## Review and test results

Two independent review axes checked standards/safety and spec/correctness.
The first workflow timed out; its preserved reviews were recovered. Focused
follow-up passes verified the fixes. No concrete defect remained in the final
reviewed scopes.

Fixed findings include dark refresh-button contrast, keyboard access to the
scrollable chart table, the unused agent-test helper, timezone initialization,
outage state after restart, attachment method labels, and separating ambiguous
delivery from transport/HTTP connectivity evidence.

- Full race suite and `make check TEST_PARALLEL=1` passed on an earlier implementation snapshot.
- The latest full gate is **not green**: `TestRecreateCodexResumesExactConversationInSameTopic` still fails intermittently, including serial execution. Its optional status-adoption check races with the natural resume hook. This is unresolved; the draft must not be marked ready based on the earlier green run.
- Isolated E2E passed in **81.627 s**; core flows passed in **8.850 s**.
- Browser suite passed for 1280×900 and 390×844, both light and dark.
- Axe reported zero violations in all four variants. Gradient contrast still
  requires visual judgment; screenshots are synthetic, not iOS validation.

Default parallel-four checks were not consistently green on the busy test Mac.
Failures varied across existing recreate, topic-name and sender timing tests.
A pristine `6eb32f5` archive also reproduced the replaced-transcript fixture
failure. Its fixture now pins the old inode so the intended replacement cannot
reuse it. Publishing replacement status before process visibility did not eliminate the
Codex recreate race, so that experimental fixture edit was reverted. Serial tests
keep every test and assertion. No failure is skipped or marked expected.

## Rollback

The old config decoder rejects unknown sections. A targeted test against the
unchanged `6eb32f5` config package verified that a default config is accepted,
adding `[dashboard]` is rejected, and removing only that section is accepted
again. To reproduce, archive that commit, add a temporary config-package test
that calls `Load` with those three inputs, and run it with the pinned Go version.

Before reverting, stop the daemon, back up the config and remove dashboard-only
keys. Keep delivery state and deduplication keys. The old binary ignores the
separate metrics file. A future incompatible metrics schema can be moved aside
with its sidecars while stopped; never restore an old delivery DB for metrics.

## Synthetic screenshots

These are generated by the authenticated browser fixture, not production data.

| Desktop | Mobile |
|---|---|
| [Light](dashboard-phase-1/desktop-light.jpg) | [Light](dashboard-phase-1/mobile-light.jpg) |
| [Dark](dashboard-phase-1/desktop-dark.jpg) | [Dark](dashboard-phase-1/mobile-dark.jpg) |

## Limits

The open bucket can be lost after a crash. Events dropped during overload and
failed writes remain gaps. Restored network state is only as recent as the last
durable flush. A full shared volume can also stop delivery; separate SQLite
files cannot prevent that. Boundary-cut counters are excluded rather than
estimated, and old daily rows in another reporting zone are not relabeled.
Current queue gauges are sampled about once a minute, not queried on refresh.
Real Telegram iOS validation, production deployment and load testing are outside
these synthetic checks.
