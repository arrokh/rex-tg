# Issue #117: Agent Board verification

Date: 2026-12-06.

This record covers the original integration of the Board UI and Rex-tg exact-session launch path as of 2026-12-06. Its measurements and browser results are historical, not a guarantee about Telegram clients or every Rex version. Current local-browser behavior is documented in the [Mini App reference](../reference.md#mini-app).

## Contract

- The Board uses the Rex state on the existing Panel agent record: `working`, `blocked`, `idle`, `done`, and `error`. Unrecognized values map to `unknown`. In particular, `idle` remains distinct from `done`.
- A card needs both the open topic ID and its current conversation ID. The server checks that the topic is live or offline, still points to that conversation, and that the conversation points back to the topic, in one store transaction.
- Exact Annotate launches pin the page to that conversation. A stale binding returns HTTP 409; it does not open the replacement session, select a topic, or create one. The original keyboard Annotate launch without a conversation ID keeps its existing behavior.
- At the time of the original integration, the Board filter used a pinned Zag 1.49.0 radio-group bundle. That bundle has since been replaced by locally served UI SDK Web Components; current package provenance, licenses, hashes, and rebuild steps are in [`internal/miniapp/third_party/ui-sdk/README.md`](../../internal/miniapp/third_party/ui-sdk/README.md).

## Historical size at the issue #117 integration

Measured on Go 1.27.3 with `go build -o <temp>/rex-tg ./cmd/rex-tg`:

| Item | Bytes |
| --- | ---: |
| Base binary at `50cb9489bee67c0410454d1952dc447746095234` | 28,994,194 |
| Integrated binary | 29,061,154 |
| Binary increase | 66,960 (0.231%) |
| Board filter bundle, uncompressed | 40,792 |
| Board filter bundle, gzip | 13,944 |
| `app.html` source, base → integrated | 46,468 → 51,063 (+4,595) |
| `app.js` source, base → integrated | 195,232 → 209,283 (+14,051) |

The browser receives the filter as gzip. The app-shell figures are source sizes; the Board code is part of the existing HTML and JavaScript shell.

## Original browser-first acceptance

- Acceptance is direct access to the daemon's Mini App URL in a normal browser; iOS and Android Telegram WebView testing is not required for this PR. Native Telegram WebViews were not run.
- The source-backed Panel/Board entry is `/app?k=<current keyboard key>&go=panel`, the same keyed URL generated for the Panel reply-keyboard button (`internal/daemon/keyboard.go`). In a browser, `app.js` sends the key to `/api/launch?go=panel`; the returned control page reads `/api/control`, where Board is a tab. This uses the existing keyboard-key flow, not a new external Panel route.
- With the default `[miniapp] tailnet_only = true`, requests must come through Tailscale Serve with Tailscale enabled on the browser device. The server verifies the current keyboard key and the Tailscale login against its learned/configured owner logins; when no login is configured or learned yet, the first use of the valid key learns that login. On a shared tailnet, configure `tailnet_users` before first use. That key can read Panel data and run the validated, deduplicated control actions. Use the existing HTTPS Serve URL and loopback listener configuration. The key is a bearer secret in the URL; do not expose or share it, and use `/rekey` if it leaks. There is no public or unauthenticated Panel/Board bypass.
- The synthetic browser fixture below is not a live daemon/Tailscale authentication test. No live browser session against the daemon was run for this docs-only update; direct browser access is the acceptance path.

## Verification

- `go test ./internal/miniapp ./internal/daemon ./internal/store` passed.
- `make check` passed, including gofmt verification, vet, staticcheck, and `go test -race ./...`.
- `go vet -tags e2e ./...` passed.
- `make e2e` passed using the isolated end-to-end suite.
- The synthetic browser regression can be run with `python3 internal/miniapp/testdata/board/server.py`, then opening `http://127.0.0.1:8765/test/smoke` in Chromium. It checks rendered state columns and filters, keyboard navigation and focus outline, desktop/mobile layout, the keyed Open in browser flow, the local one-use-ticket/cookie flow, page-bound prompt sends with durable action IDs including simultaneous Board tabs, distinct sessions in one folder, stale-link refusal, exact Annotate binding, and return focus. The fixture omits Telegram's external script and contacts no Telegram or Rex service.
- Historical follow-up browser checks passed in isolated Chromium at 1280 px and 390 px. The current synthetic smoke was also run in isolated Chromium at desktop and 390 px; all checks passed, including the new prompt path. They cover the keyed **Open in browser** shortcut (no Telegram URL fragment), opening the Board despite a different saved tab, no horizontal scrolling, a status change on the scheduled refresh, stale-card refusal through a refresh failure and manual retry, and a nonzero scroll position and focus after returning from Annotate.
- The earlier UI lane reported passing synthetic Chrome checks for desktop and phone layout, keyboard status filtering, per-session Annotate histories, stale-card handling, and Board return state. Those checks used synthetic fixtures.
- Native Telegram WebView testing is **not required** for this PR and was **not run** on iOS or Android. No test Telegram account or device setup was used. No real user data, sessions, or credentials were used.
