# UI SDK Web beta.24: additional candidates for rex-tg

**Source pin.** The Mini App build pins `@ui-sdk/web` and `@ui-sdk/core` to `0.1.0-beta.24`; see the [build manifest](../../internal/miniapp/third_party/ui-sdk/package.json) and [package provenance and integrity](../../internal/miniapp/third_party/ui-sdk/README.md). Component links below point to Markdown shipped in that installed version, not the rolling website. The current bundle's registrations are in [`board-ui.js`](../../internal/miniapp/third_party/ui-sdk/src/board-ui.js). Run `npm ci` in `internal/miniapp/third_party/ui-sdk` to read the local links. The cost table records component imports; the browser table records synthetic Board refresh behavior.

These priorities record the initial research order. The current implementation status follows the recommendations.

| Priority | Candidate and rex-tg need | Limitations and trade-offs |
| --- | --- | --- |
| **P1 — prototype one sheet** | **Drawer** fits Annotate's Add/Edit Note and Review sheets. `sheetUI` currently builds a Dialog sheet and manually resizes it to the visual viewport; Drawer adds a draggable, keyboard-aware sheet, a handle, and scroll-to-drag behavior ([beta.24 Drawer: scrollable content and accessibility](../../internal/miniapp/third_party/ui-sdk/node_modules/@ui-sdk/web/docs/components/drawer.md#scrollable-content), [page integration](../../internal/miniapp/third_party/ui-sdk/node_modules/@ui-sdk/web/docs/components/drawer.md#page-integration); current [`sheetUI`](../../internal/miniapp/app.js#L4108-L4146) and [note sheet](../../internal/miniapp/app.js#L4344-L4364)). | Not a drop-in: rex-tg also wires Telegram Back, restores the page's scroll position after the iOS keyboard closes, and owns close callbacks. A swipe can dismiss an editor with unsaved text, so test dismissal/retention and Telegram safe areas before broadening the migration. Prototype one sheet and preserve its existing focus and Back behavior. |
| **P2 — targeted cleanup** | **Shortcut utilities** map to Annotate's `J`/`K` block navigation, note-editor shortcuts, and Review shortcut. `registerShortcut`, `formatShortcut`, and `ariaKeyshortcuts` provide platform-aware labels, input handling, scopes, and cleanup ([beta.24 Shortcuts: typing and scopes](../../internal/miniapp/third_party/ui-sdk/node_modules/@ui-sdk/web/docs/utilities/shortcuts.md#while-someone-is-typing), [display and ARIA](../../internal/miniapp/third_party/ui-sdk/node_modules/@ui-sdk/web/docs/utilities/shortcuts.md#show-the-keys); current [sheet shortcuts](../../internal/miniapp/app.js#L4427-L4435), [Review](../../internal/miniapp/app.js#L4656-L4665), and [J/K navigation](../../internal/miniapp/app.js#L4792-L4807)). | Existing handlers deliberately avoid text controls and open sheets. Keep those exclusions: scopes or popup layers must match rex-tg's custom `.scrim` sheets, and J/K moves focus among dynamically rendered answer blocks. Start with one shortcut path; don't register duplicate global handlers or change its semantics. |
| **P2 — browser fallback only** | **Alert Dialog** could replace `window.confirm` in app-owned confirmation flows when Telegram's native popup APIs are unavailable. The SDK supplies an accessible modal confirmation and can keep an async action pending with an error state ([beta.24 Alert Dialog: confirm helper, async action, accessibility](../../internal/miniapp/third_party/ui-sdk/node_modules/@ui-sdk/web/docs/components/alert-dialog.md#confirm-from-anywhere), [async action](../../internal/miniapp/third_party/ui-sdk/node_modules/@ui-sdk/web/docs/components/alert-dialog.md#async-action), [accessibility](../../internal/miniapp/third_party/ui-sdk/node_modules/@ui-sdk/web/docs/components/alert-dialog.md#accessibility)). | `confirmAsk` already prefers Telegram `showPopup`/`showConfirm` and reaches `window.confirm` only as fallback ([current implementation](../../internal/miniapp/app.js#L1904-L1919)). Keep Telegram's native confirmation. A UI dialog is not authorization or an at-most-once guard; retain server-side action checks and IDs. |
| **P3 — defer unless standardizing feedback** | **Toast** could unify action-result announcements: beta.24 has typed notifications, a shared live region, queuing, and promise updates ([beta.24 Toast usage and accessibility](../../internal/miniapp/third_party/ui-sdk/node_modules/@ui-sdk/web/docs/components/toast.md#usage), [accessibility](../../internal/miniapp/third_party/ui-sdk/node_modules/@ui-sdk/web/docs/components/toast.md#accessibility)). | rex-tg already has status/alert roles, a three-item cap, haptics, an optional Open action, and explicit uncertain-send text in its custom `toast()` ([implementation](../../internal/miniapp/app.js#L1992-L2019)). Preserve the unknown-outcome wording and never turn a notification retry into another send. SDK toasts are unstyled and would need the app's theme and safe-area placement. |

## Defer or reject for current UX

- **`createAsyncOptions` / Combobox:** the helper debounces, cancels stale requests, and pages server results ([beta.24 utility](../../internal/miniapp/third_party/ui-sdk/node_modules/@ui-sdk/web/docs/utilities/async-options.md#load-results)). rex-tg's Agent/Topic search filters an already loaded state locally, and New agent's folder query filters the already loaded directory children ([folder filtering and fetch](../../internal/miniapp/app.js#L3877-L3930)). A Combobox would change these free-text filters into option selection; the helper becomes useful only if rex-tg adds a server-side search endpoint.
- **Checkbox Group for Templates:** although the surface looks like multi-select, the current UI preserves the order in which templates were selected and sends their text in that order ([selection logic](../../internal/miniapp/app.js#L5088-L5103), [SDK Toggle use](../../internal/miniapp/app.js#L5350-L5373)). Beta.24 Checkbox Group returns checked values in DOM order ([group contract](../../internal/miniapp/third_party/ui-sdk/node_modules/@ui-sdk/web/docs/components/checkbox.md#group)); replacing the current controls without separately retaining selection order would change the message sent. Keep the existing Toggle unless that behavior is deliberately redesigned.

## Initial recommended sequence

1. **First fix the refresh behavior measured below.** Then test [Progress](../../internal/miniapp/third_party/ui-sdk/node_modules/@ui-sdk/web/docs/components/progress.md) for slow initial loads and manual reloads, not every background poll. Use an indeterminate state, not invented completion percentages. Use [Collapsible](../../internal/miniapp/third_party/ui-sdk/node_modules/@ui-sdk/web/docs/components/collapsible.md) for optional agent details. Mount heavy content on demand; hiding mounted content alone does not reduce DOM work.
2. **Prototype Drawer on phones** as above. For desktop and iPad keyboards, group the text-size and theme controls with [Toolbar](../../internal/miniapp/third_party/ui-sdk/node_modules/@ui-sdk/web/docs/components/toolbar.md) so Tab enters once and arrows navigate. Try [Command](../../internal/miniapp/third_party/ui-sdk/node_modules/@ui-sdk/web/docs/components/command.md) inside the existing Dialog to find a linked session or open a view. Provide a visible trigger on touch devices. Disambiguate duplicate names, revalidate the exact pair, and keep sends out of quick navigation.
3. **Only if useful:** [Timeline](../../internal/miniapp/third_party/ui-sdk/node_modules/@ui-sdk/web/docs/components/timeline.md) for dated automation runs already available to the UI. Do not infer past transitions from current Board state. Preserve explicit unknown outcomes and never retry from history automatically.

### Implementation update: draft PR #128

The current branch implements the four phases above with the locally bundled beta.24 package. These were research priorities, not a requirement to migrate every existing control.

- **Phase 1 — refresh and progressive disclosure:** Board refresh keeps keyed cards, moves only changed cards, preserves exact action focus, and defers rendering while another tab is active. Polling still updates state. Progress appears for initial/manual loads, not background polls; Collapsible shows agent details on demand.
- **Phase 2 — sheets:** Drawer powers the existing sheets and keeps their close, Back, and focus behavior.
- **Phase 3 — navigation and settings:** Toolbar groups display settings. Command opens views and revalidates the exact topic/session pair; it does not send prompts.
- **Phase 4 — confirmations, history, and layout:** Alert Dialog handles app-owned confirmation fallback. Timeline shows only available run records, labels its limited history, and never retries an unknown outcome. Resizable Changes panes are enabled at desktop widths; at phone and iPad widths, the selected change uses the existing full-width detail view.

The locally served UI-SDK JavaScript is 509,453 bytes raw and 177,766 bytes gzip (SHA-256 `31cdaaf3e6deef131658040b46ceef6de5a0421eec2c4bc026030e44b5dd9d16` for the raw file). It is bundled locally; the app adds no CDN dependency.

The three shortcut helpers above added 52 gzip bytes in a separate import experiment: named imports from `@ui-sdk/web` exposed as `window.testShortcuts={ariaKeyshortcuts,formatShortcut,registerShortcut}`. This is not the cost of implementing shortcuts or a command palette.

## Local measurements on PR #128 (447eef0)

### Fix refresh before adding controls

On the [synthetic fixture](../../internal/miniapp/testdata/board/server.py), open the Board with 10 cards in a fresh Chromium session. Focus the first Annotate button. Leave the data unchanged for one successful five-second refresh. In this test the same button remained in the document, but focus moved to its parent card. [drawBoard](../../internal/miniapp/app.js#L2730) clears the grid, then restores focus by pair, not action. [render](../../internal/miniapp/app.js#L3957) also redraws inactive tabs.

In a separate run, compare descendant element identities before and two animation frames after the next control response. Track removed subtrees with MutationObserver. Of 205 Board descendants, 30 were new. The hidden Agents panel reused all 272 descendants, but 246 were in removed subtrees and present again afterward. These counts describe DOM work, not CPU time or a measured speedup.

Keep columns and cards mounted on unchanged responses. Patch changed values and move only affected cards. Keep the exact focused action if still valid. Do not skip binding checks, pending sends, stale-card invalidation, counts or retry state. Refresh data independently of hidden tab rendering. Test unchanged polls, a status move, a replaced session and a return from Annotate.

The final benchmark uses a separate synthetic fixture with 10, 50 or 200 sessions. Each run measures 10 unchanged refreshes, then one status move and one topic/session replacement. Local Chromium results:

| Viewport | Sessions | Median refresh | P95 refresh |
| --- | ---: | ---: | ---: |
| 390px | 10 | 48.6 ms | 50.4 ms |
| 390px | 50 | 48.7 ms | 49.2 ms |
| 390px | 200 | 48.8 ms | 51.1 ms |
| 1280px | 10 | 48.2 ms | 50.9 ms |
| 1280px | 50 | 48.8 ms | 51.3 ms |
| 1280px | 200 | 48.9 ms | 49.9 ms |

These browser checks used an isolated Chromium session. Lightpanda failed on the pinned SDK in this environment with `Cannot read from private field`.

All six runs detached zero cards on unchanged refreshes and preserved exact action focus. A status move and a session replacement each detached only one affected card. The Long Tasks API reported zero long tasks in every run. These measurements include the fixture HTTP request and animation-frame checks; they are not a claim about Telegram, Rex, or CPU-bound work.

The browser smoke passed at 390px. It checks Board keyboard navigation and accessible names, 42px Board actions, focus return from confirmation, command safety, Timeline list semantics and ArrowDown navigation, and the existing send/session safety checks. Each status filter removes unrelated columns and their counts. Unchanged refreshes preserve card text nodes, expanded automation details, and Timeline focus. In Review, Meta/Ctrl+Enter in the portaled delete confirmation does not send notes; the same shortcut still sends once from inside the drawer. Axe 4.12.1 reported zero violations on the Board and Timeline at 390px and on Changes detail at 1280px. Removing the generic-role status badge label also cleared the Changes audit's incomplete ARIA check. The confirmation-dialog audit had zero violations; Axe could not determine one contrast result because the dialog backdrop overlaps content. Manual text-to-dialog contrast was 5.53:1. At 820px, Board cards used multiple columns and Changes used the full-width detail view. At 1280px, Changes used a 34/66 resizable split; ArrowRight moved the keyboard separator from 34% to 35%.

### Cost of additional Web Component registrations

Same pinned dependencies and [build flags](../../internal/miniapp/third_party/ui-sdk/package.json). Baseline matched the checked-in JavaScript byte for byte: 410,836 bytes raw, 143,926 bytes gzip. Incremental gzip bytes below exclude application code, styles and runtime work. Shared dependencies and import order affect totals. Do not add independent rows together.

| Extra import(s), in order | Extra gzip bytes |
| --- | ---: |
| accordion | +2183 |
| collapsible | +1031 |
| alert-dialog | +75 |
| toast | +9722 |
| drawer | +3535 |
| menu | +11567 |
| toolbar | +1881 |
| tooltip | +3535 |
| popover | +2372 |
| command | +5764 |
| combobox | +11026 |
| autocomplete | +7475 |
| listbox | +3950 |
| progress | +1312 |
| resizable | +8100 |
| scroll-area | +7040 |
| timeline | +1358 |
| preferences | +506 |
| switch | +1100 |
| checkbox | +3341 |
| segmented-control | +606 |
| number-input | +8686 |
| date-picker | +15576 |
| time-input | +10214 |
| pagination | +2021 |
| token-input | +10017 |
| trigger-menu | +10963 |
| alert-dialog + progress + collapsible | +2,440 |
| above + drawer + command | +11,735 |

Reproduce from `internal/miniapp/third_party/ui-sdk` after `npm ci`. The test builds in memory and does not overwrite served assets. Substitute other import names as needed.

```sh
node <<'NODE'
const fs = require('fs'), esbuild = require('esbuild'), cp = require('child_process')
const source = fs.readFileSync('src/board-ui.js', 'utf8')
let base = 0
for (const names of ['', 'progress', 'alert-dialog progress collapsible', 'alert-dialog progress collapsible drawer command']) {
  const contents = source + names.split(' ').filter(Boolean).map(n => '\nimport "@ui-sdk/web/'+n+'"').join('')
  const result = esbuild.buildSync({
    stdin: {contents, resolveDir: process.cwd(), sourcefile: 'src/board-ui.js'},
    bundle: true, minify: true, format: 'iife', target: 'es2018',
    legalComments: 'none', outfile: 'test.js', write: false
  })
  const input = result.outputFiles.find(f => f.path.endsWith('.js')).contents
  const bytes = cp.execFileSync('gzip', ['-n', '-9', '-c'], {input}).length
  if (!names) base = bytes
  console.log(names || 'baseline', bytes, bytes - base)
}
NODE
```
