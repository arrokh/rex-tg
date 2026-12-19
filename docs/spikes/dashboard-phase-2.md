# Dashboard Phase 2 verification

Issue: [#147](https://github.com/arrokh/rex-tg/issues/147).
Scope: activity, matched-coverage efficiency, incidents and local anomaly observations.
All dashboard data below comes from the checked-in synthetic fixture. No production
bot, transcript, pane, or state was used. The test server does not contact Telegram
or Rex. This records implementation evidence, not a guarantee of defect-free operation.

## Synthetic browser screenshots

The authenticated browser test captured the full dashboard at 1280×900 and
390×844 in both themes. The anomaly card is labeled as an informational
observation; it does not change dashboard health status or trigger an alert.

| Viewport | Light | Dark |
|---|---|---|
| Desktop, 1280×900 | [PNG](dashboard-phase-2/desktop-light.png) | [PNG](dashboard-phase-2/desktop-dark.png) |
| Mobile, 390×844 | [PNG](dashboard-phase-2/mobile-light.png) | [PNG](dashboard-phase-2/mobile-dark.png) |
| Mobile incident inspection, 390×844 | [PNG](dashboard-phase-2/mobile-incident-light.png) | — |

The same browser run checks the local one-time ticket and authenticated reads,
real Tab/Enter navigation and Space activation, chart text alternative,
theme/viewport overflow, refresh lifecycle, and zero accessibility violations.
It invokes the `dashboard.agent-test.js` helper in the browser; running that
helper file alone with Node does not execute its assertions. The suite closes
its owned browser session after the test.

## Verification results

These checks were run from the Phase 2 worktree after the latest acceptance
test updates. The browser artifacts were written with `DASHBOARD_ARTIFACTS` to
retain the screenshots above.

| Command | Result |
|---|---|
| `node --test internal/miniapp/dashboard.test.js` | Pass, 16 tests |
| `mise exec -- go test ./internal/metrics/` | Pass |
| `mise exec -- make check` | Pass: gofmt, go vet, staticcheck, and full race suite |
| `mise exec -- go vet -tags e2e ./...` | Pass |
| `mise exec -- go vet -tags browser ./internal/miniapp` | Pass |
| `mise exec -- make e2e` | Pass: 76.289s on the latest worktree |
| `npm ci` in `internal/miniapp/third_party/ui-sdk` | Pass in a clean verification worktree: 4 packages, 0 vulnerabilities |
| `npm run build` in `internal/miniapp/third_party/ui-sdk` | Pass |
| `DASHBOARD_ARTIFACTS=<temporary-dir> mise exec -- go test -tags browser -run TestDashboardBrowser -v ./internal/miniapp` | Pass: 15 authenticated reads; desktop/mobile, light/dark; real keyboard input; mobile incident inspection without hover; no axe violations |

## Follow-up acceptance tests

| Command | Result |
|---|---|
| `mise exec -- go test ./internal/metrics/ -run 'TestIssueMatchedCoverageFixtureSurvivesDailyRollup|TestIncidentTimelineSurvivesRestartAcrossRepeatedDSTHourAndLockedReplay|TestTrafficAnomalyRemainsStableAfterStorageRestartAndReplay|TestTurnOutcomeWithoutObservedStartHasNoDurationSample' -v` | Pass: A+B HTTP and B+C turn coverage gives 5 requests/turn before and after daily rollup; disjoint coverage stays N/A |
| `mise exec -- go test ./internal/daemon/ -run 'TestBatchFailureReplaysTrackerOnceAndRestoresSnapshot|TestCommittedTurnActivityIsCountedOnceWithoutContent|TestLockedDashboardMetricsDoNotBlockFakeDeliveryOrRestart|TestLateFinalDoesNotReplaceInterruptedOutcome|TestCompletionWithoutObservedStartHasNoDurationSample' -v` | Pass |
| `mise exec -- go test -tags browser -run TestDashboardBrowser -v ./internal/miniapp` | Pass: keyboard navigation, pagehide, 15 authenticated reads, and mobile incident status/time/duration/recovery text visible without hover or clipping |

The matched-coverage fixture stores 30 HTTP attempts in A, 10 non-poll attempts
and 2 completions in B, then 8 completions in activity-only C. It reports 5
requests per turn from B before and after daily rollup; a separate disjoint
fixture remains N/A before and after rollup. The mobile browser test opens the
Incidents section at 390×844 and verifies a resolved network incident's status,
end time, duration, and recovery evidence are visible without hover or clipping.
The screenshot above records that view using only the synthetic dashboard
fixture.

The storage recovery fixture spans local midnight and the repeated fall-back
hour. It holds a SQLite write lock through the recovery write, retries after
unlock, reopens the database, and verifies one incident with 15 minutes on the
first local day and 2.5 hours on the 25-hour day. A separate fake-daemon test
holds the metrics database lock during one reply, releases it, restarts, and
checks that delivery remains exactly once and the authenticated dashboard
opens again. Turn tests verify that a failed transcript batch contributes
activity only after retry, a saved-cursor restart does not duplicate it, a late
final does not replace `interrupted`, and a completion without an observed
start has no duration sample. A persisted 14-bucket anomaly fixture keeps the
same state and start boundary after storage reopen and idempotent replay.

Proposed anomaly thresholds and incident grouping boundaries remain display
defaults, not approved alert rules. Anomaly alerting stays disabled until the
comparable series, zero-baseline rule, outage start criterion, grouping
boundaries, and threshold calibration are explicitly approved.
