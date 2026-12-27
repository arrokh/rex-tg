# Dashboard Phase 3 verification

Issue: [#148](https://github.com/arrokh/rex-tg/issues/148).
Scope: period and version comparisons, the hourly heatmap, and CSV and JSON exports.
All data is synthetic. No production bot, transcript, pane or state was used.

## Limits and budget

`BenchmarkDashboardYearAnalysis` stores a year of daily totals with two builds a day before the last 30 days, and 30 days of five-minute detail. It compares the builds by source and day, and encodes the CSV. Measured on an Apple M4 Max with `-benchtime 10x`:

| Measure | Result |
|---|---|
| Read, aggregate and encode | 136 ms |
| Peak heap above the start | 33 MB |
| CSV size | 5.8 MB |

The query is close to the limit of 50,000 breakdown values. This supports the limits of 16 MiB for each file, 3 seconds of database time and two analyses at once.

## Screenshots

| View | Light | Dark |
|---|---|---|
| Comparison, 1280×900 | [PNG](dashboard-phase-3/compare-desktop-light.png) | [PNG](dashboard-phase-3/compare-desktop-dark.png) |
| Comparison, 390×844 | [PNG](dashboard-phase-3/compare-mobile-light.png) | [PNG](dashboard-phase-3/compare-mobile-dark.png) |
| Heatmap, 1280×900 | [PNG](dashboard-phase-3/heatmap-desktop-light.png) | [PNG](dashboard-phase-3/heatmap-desktop-dark.png) |
| Heatmap, 390×844 | [PNG](dashboard-phase-3/heatmap-mobile-light.png) | [PNG](dashboard-phase-3/heatmap-mobile-dark.png) |

## Checks

| Command | Covers |
|---|---|
| `go test ./internal/metrics/` | Fair rates, mid-bucket upgrade, zero and missing baselines, partial day, clock changes, retention, zone change, mixed histograms, matched coverage, limits, cancellation, CSV and JSON parity |
| `go test ./internal/miniapp/` | Authorization, filters, download headers, errors, disconnect |
| `node --test internal/miniapp/*.test.js` | Formatting, signed download, refused error pages, revised snapshots, unsupported clients |
| `go test -tags browser -run TestDashboardBrowser ./internal/miniapp` | The page with a real metrics database, layout, axe audit, local download, fallback, expired session |
| `make check`, `make e2e`, `go vet -tags e2e ./...` | The whole repository |

## Not verified

- No download was tried in a real Telegram client. The page blocks downloads in Telegram for iPhone and Android because those apps are assumed not to save such files. Telegram Desktop is allowed to try.
- The files were read by CSV and JSON parsers, not opened in a spreadsheet program.
