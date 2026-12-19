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

The same browser run checks the local one-time ticket and authenticated reads,
keyboard-named controls, chart text alternative, theme/viewport overflow,
refresh lifecycle, and zero accessibility violations. It invokes the
`dashboard.agent-test.js` helper in the browser; running that helper file
alone with Node does not execute its assertions. The suite closes its owned
browser session after the test.

## Verification results

These checks passed against the Phase 2 branch. The browser artifacts were
written with `DASHBOARD_ARTIFACTS` to retain the screenshots above.

| Command | Result |
|---|---|
| `node --test internal/miniapp/dashboard.test.js` | Pass, 16 tests |
| `mise exec -- go test ./internal/metrics/` | Pass |
| `mise exec -- make check` | Pass: gofmt, go vet, staticcheck, and full race suite |
| `mise exec -- go vet -tags e2e ./...` | Pass |
| `mise exec -- go vet -tags browser ./internal/miniapp` | Pass |
| `mise exec -- make e2e` | Pass |
| `npm ci` in `internal/miniapp/third_party/ui-sdk` | Pass in a clean verification worktree: 4 packages, 0 vulnerabilities |
| `npm run build` in `internal/miniapp/third_party/ui-sdk` | Pass |
| `DASHBOARD_ARTIFACTS=<temporary-dir> mise exec -- go test -tags browser -run TestDashboardBrowser -v ./internal/miniapp` | Pass: 14 authenticated reads; desktop/mobile, light/dark; agent assertions; no axe violations |

Proposed anomaly thresholds and incident grouping boundaries remain display
defaults, not approved alert rules. Anomaly alerting stays disabled until the
comparable series, zero-baseline rule, outage start criterion, grouping
boundaries, and threshold calibration are explicitly approved.
