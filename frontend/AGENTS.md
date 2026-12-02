# Frontend

Vue 3 + Vite + Tailwind CSS 4 dashboard. Dev server at http://localhost:5173 (proxies API calls to `:8443`). Production build is embedded in the Go binary.

## Commands

```bash
npm install          # install dependencies (node_modules/)
npm test             # Node-native focused frontend unit tests
npm run dev          # hot-reload dev server → http://localhost:5173
npm run build        # production build → dist/
npm run lint         # eslint check
npm run lint:fix     # eslint auto-fix
```

After `npm run build`, run `make embed` from the repo root to copy `dist/` into
`backend/internal/server/ui_dist/` so it gets embedded in the Go binary. That
directory is a build artifact and is **not committed**; `make build` will build
the UI for you when it is empty, but it will not rebuild one that is already
there, so `make embed` (or `make build-all`) is what picks up a frontend
change.

## Stack

- **Vue 3** Composition API with `<script setup>` everywhere
- **Pinia** for global state
- **Vue Router 5** — routes defined in `src/router/`
- **Tailwind CSS 4** (PostCSS plugin)
- **CodeMirror 6** — `@codemirror/lang-javascript`, `@codemirror/lang-python`, `@codemirror/lang-json`, `@codemirror/theme-one-dark`, `@codemirror/merge` (side-by-side / unified diff in FunctionDiff.vue)
- **@lucide/vue** icons (tree-shaken per-import)
- **axios** for HTTP
- **markdown-it** + **highlight.js** — render assistant chat messages (markdown + fenced-code highlight) in the AI view

## Key Files

| Path | Purpose |
|---|---|
| `src/api/client.js` | Axios instance; injects `X-Orva-API-Key`, and dispatches an `orva:unauthorized` window event on any 401 — `App.vue` listens and redirects to sign-in, because an expired session used to leave every list silently blank |
| `src/api/endpoints.js` | Every API helper function (one per endpoint) |
| `src/api/managedExposure.js` | Managed custom-route and inbound-webhook wire adapter. Validates canonical owner/trigger UUIDs and decimal-string counters, forwards the inspected `version`/`expected` pair unchanged, and maps 409 to a `stale` error the views retire into a re-read rather than a retry. Nothing is synthesised: never build a CAS body from a list row |
| `src/router/` | Vue Router route table |
| `src/components/layout/Sidebar.vue` | Same flat, task-ordered navigation on desktop and mobile; managed Routes and Policies follow Functions, both under the same capability gate. The mobile drawer scrolls, closes on selection, and is excluded from keyboard navigation while closed. |
| `src/stores/auth.js` | Auth state + login/logout |
| `src/stores/confirm.js` | Global confirmation modal store |
| `src/stores/events.js` | Persistent SSE connection to `/api/v1/events` |
| `src/stores/ai.js` | AI chat store: conversations, timeline, streaming client (fetch + ReadableStream, NOT EventSource — the chat POST carries a body), provider/model/settings, + message actions (regenerate / editAndResend / deleteMessageFrom / retry / stop / renameConversation / exportActive) |
| `src/views/AI.vue` + `src/components/ai/*` | Native Vue agentic chat UI; talks to `/api/v1/ai/*`. Components: `ConversationRail`, `ChatHeader`, `EmptyState` (greeting + click-to-fill starter prompts), `Composer` (textarea + `ReasoningMenu` + `ModelMenu` + Send/Stop), `MessageList`, `Message`, `MessagePart` (markdown-it + fenced → `CodeBlock`, thinking → `ThinkingBlock`), `ToolCallCard`, `TypingIndicator`, `ScrollToBottom`, `ErrorCard`, `AISettingsPanel`. AI **configuration** (providers, keys, defaults) is centralized on the Settings page via `AISettingsPanel` (rendered in `Settings.vue`'s "AI assistant" card, anchor `#ai`); the chat's gear + no-provider banner deep-link there (`router.push({name:'settings', hash:'#ai'})`). Settings and the chat composer share the active provider/model selection, persisted server-side via `PUT /api/v1/ai/selection`; reasoning remains available in the composer. |
| `src/stores/system.js` | System info (version, runtime stats) |
| `src/views/Editor.vue` | Function editor + a one-line result strip (Run, status, duration, one log line, suggest-fix, link to the workbench). Builds are headless: Deploy carries its own progress, the strip shows the newest build line plus `View log`, and the build-log Modal is raised only by a failure or on demand |
| `src/views/FunctionPermissions.vue` + `src/components/permissions/*` | Staged dedicated permissions page: current access first, explicit Edit/Create, guided service/actions/resources/review, then final changes review before Save. JSON is read-only under Advanced. Owns an independent draft; no route or production API wiring yet. Preview never widens capabilities or applies permissions. |
| `src/utils/permissionsModel.js` | Advisory policy validation and owned view-model adapter. Host metadata is separate from authorable policy; revisions stay decimal strings. Server authorization remains authoritative. |
| `src/composables/usePermissions.js` + `src/api/permissions.js` | Real request controller and strict UI-to-wire adapter, exercised by live scratch pooled KV and buffered-call workflows. Correlates owner-scoped responses and preserves acknowledgement/error ordering; production routing remains unregistered. |
| `src/views/IAMPolicies.vue`, `IAMPolicyDetail.vue`, `FunctionPermissionSources.vue` | Managed-only policy list, saved-policy detail, and function permissions. Saved policies show defined permissions, pinned functions, and readable history separately. Attach and update offer distinct function selections and use the same server-side impact review. A function’s Permissions page shows its actual approval state. Conflicts invalidate authority freshness without discarding the draft. The dashboard links and routes require authenticated `/api/v1/iam/capabilities` with `managed: true`. |
| `src/components/permissions/EffectiveAccess.vue` + `src/composables/useIAMResource.js` | Human-readable effective/stored/stale authority and owner-correlated request lanes. Source invalidation never aborts its own mutation; only an authoritative current response restores freshness. The inline-only presentation is explicitly scoped and never receives the effective union as its draft. |
| `src/utils/rowNav.js` | Whole-row navigation for lists: `rowNav(router, to)` / `rowAction(fn)` run on a row click unless it starts in a control (decided from `composedPath()`, not `target.closest`, because a control that re-renders on click - the copy button swaps its icon - is already detached when the event reaches the row), a text selection exists, or it is not the primary button. The name stays a real `<router-link>`/`<button>` so keyboard users have a target. Functions, Channels, CronJobs use it; Deployments/KV/Activity/Invocations already had the pattern |
| `src/views/Editor.vue` (View / Edit) | An existing function opens in **view** (read-only editor; Reset, Deploy, Rollback and the Config items Settings/Env/Deps/Secrets hidden; Cmd/Ctrl-S, `deployFunction`, `resetForm` and `rollbackToVersion` are guarded by `viewMode`). **Edit** is an explicit `SegmentedControl` (`components/common/SegmentedControl.vue`, radiogroup, "Mode") next to the name; `/functions/new` is always edit and has no switch. The mode is mirrored in `?mode=edit` and reaches the Editor as the `mode` **route prop** (`editorProps` in `router/index.js`), never `useRoute()`, because the view is keep-alived; a different function resets to view. Edit → View with unsaved code/deps/form/env asks "Discard changes?" (confirm store) and Discard restores the baseline taken after load/deploy/rollback. A route test must mount the Editor with the same `editorProps` and `?mode=edit` to reach Deploy. In managed mode (`managedIAM` store available) secret names come from the read-only `GET /functions/{id}/secrets`; secret writes and Deploy's settings/env save use `/functions/{id}/configuration/{secrets,settings}` with `expected`/`current_artifact` read fresh from `GET …/configuration` immediately before each write (never reused; 409 stops with a reload message). Deploy sends settings only when settings or env differ from the loaded record; description is not managed configuration. Legacy requests are unchanged. |
| `src/components/common/CodeEditor.vue` | `readOnly` is reactive: held in a `Compartment` and reconfigured in place, so a View/Edit switch keeps buffer, scroll and selection. It uses `EditorState.readOnly`, not `editable`, so the content stays focusable, selectable and copyable |
| `src/utils/editorSyntax.js` | Local CodeMirror syntax hints for the authored entrypoint. The filename selects JS vs TS grammar; errors appear as gutter dots and inline marks, without an all-clear status or problems panel. The editor has an accessible name, announces the first error's line and column to screen readers, and soft-wraps long lines below 640px. An incomplete parse stays unmarked rather than claiming success. These hints never block Deploy; the jailed runtime/tsc build is authoritative. |
| `src/views/TestWorkbench.vue` | `/functions/:name/test` — the request workbench: method/path/headers/body, saved fixtures, run history, full stderr + `orva.log.*` output |
| `src/stores/testbench.js` | Test-run state keyed by function id, shared by the editor strip and the workbench. Owns the invoke, the fixtures, and the log fetch |
| `src/views/InvocationsLog.vue` | Execution history drawer + request panel + replay button + suggest-fix |
| `src/views/Settings.vue` | System settings, browser session lifetime, backup/restore, and storage |
| `src/views/InboundWebhooks.vue` | Route dispatcher for `/functions/:name/inbound-webhooks`: the managed view when `/api/v1/iam/capabilities` reports managed, otherwise `LegacyInboundWebhooks.vue` (the pre-managed implementation, kept byte-identical). Managed selectors are exact UUIDs and there is no `/sign` endpoint, so the two cannot share one component |
| `src/views/ManagedInboundWebhooks.vue` + `src/components/exposure/ManagedInboundWebhooksPanel.vue` | Managed inbound triggers. The URL carries a name; the owner UUID comes only from the managed function directory and an unknown name is refused, never resolved by guess. Create/update/pause/resume/delete each read the trigger and its owner authority immediately before writing; a 409 keeps the draft and refreshes, a 403 flips the panel read-only. The secret is shown once with a copy-now note and a published badge per row |
| `src/views/ManagedRoutes.vue` + `src/components/exposure/ManagedRoutesPanel.vue` | Managed custom routes (`/routes`, `meta.managedIAM`). Lists version/publication state, creates, rebinds and deletes. Save always inspects the path with the intended owner first (so a rebind carries both owners), keeps the draft on 409 and requires a deliberate re-save; 403 is a read-only state. The sidebar entry sits after Functions under the same capability gate as Policies |
| `src/views/Dashboard.vue` | System overview; its Server response time card uses `response_latency_ms` (full public invoke handler), not the shorter `latency_ms` proxy interval |
| `src/views/Traces.vue` | Trace list with filters + outlier badges; generation guards discard obsolete successes and failures, including after deactivation |
| `src/views/TraceDetail.vue` | Single-trace waterfall + span detail; active-only non-overlapping five-second refresh and manual Refresh retain the last snapshot with a stale notice on failure |
| `src/components/traces/TraceWaterfall.vue` + `src/utils/traceLayout.js` | Shared ruler and bounded focus/zoom windows, zero-duration markers, visible status/cold labels and execution-scoped log selection. Code spans do not imply nested SDK context or code-span log correlation |
| `src/views/FunctionDiff.vue` | Side-by-side / unified source diff between two deployments (CodeMirror merge) + rollback CTA. Takes `name`/`from`/`to` as route props (keep-alive safe). GitHub-style theme: line tints + `+`/`-` marker column, library text marks off (`highlightChanges: false`) |
| `src/utils/lineDiff.js` | `diffConfig.override` for the merge view: line-level diff first, character diff only inside changed lines (the library default scanLimit 500 collapses any big edit to one chunk; unbounded takes ~15 s on 3,000 lines) |
| `src/utils/diffMarks.js` | Word-level marks only inside edited lines (not wholly added/removed lines, not whitespace-only edits, not marks covering ~the whole line) |
| `src/utils/aiPrompts.js` | `buildPromptText()` (code gen) + `buildFixSuggestionPrompt()` (debug) |
| `src/utils/rollbackDiff.js` | `describeSnapshotDiff()` — shared settings/env diff lines (Editor, Deployments, FunctionDiff) |
| `src/templates/index.js` | Built-in function templates (including `ts_hello`, `py_stream_llm`) |

## Theming

Two themes, night and day, both warm neutrals. `@theme` in `src/style.css` is the
night default; `:root[data-theme='day']` overrides the same token names and wins
on specificity. Every colour utility resolves through `var(--color-*)`, so
re-declaring tokens flips the app without touching markup.

- **A new colour token needs a value in BOTH blocks**, or an entry on the shared
  list in `test/themeContrast.test.js` with a reason. The test fails the build
  otherwise, and it parses each block separately so a second theme cannot pass
  vacuously against the first one's values.
- **Never `text-white`, `ring-white`, `border-white` or `bg-black`.** Use
  `text-foreground-strong`, `ring-focus-ring`, `border-focus-ring`, `bg-scrim`.
  A white focus ring is invisible on a day-theme field.
- **`--color-foreground-strong` is not white.** It is "maximum contrast against
  the canvas" and becomes near-black in day. Text on a saturated brand fill wants
  `--color-primary-foreground`, which stays white in both, and a label on a solid
  *status* fill wants `--color-status-foreground`, which stays near-black in both
  because those fills are light in both. `text-background` on a fill is the same
  mistake wearing a third name: it put the "Live" chip at 2.13:1 by day.
- **Do not fade a muted token with alpha.** `text-foreground-muted/40` measures
  1.85:1 in day and 2.38:1 at night; the token is already the muted step. This
  includes `placeholder-foreground-muted/NN`, which is the same rule spelled
  differently and is why it outlived the first sweep. Both are banned at source
  by `test/responsive.test.js`.
- Theme resolution is an inline script in `index.html`, above the stylesheet,
  because the app bundle is deferred and would otherwise flash night first.
  `composables/useTheme.js` owns the preference (`localStorage['orva:theme']`,
  absent = follow the OS) and the `theme-color` meta swap.
- The **code editor stays dark in both themes** and sits on a mat in day.

## Helper text measure

Intro and helper text uses `measure` (`style.css`): full container width with
`text-wrap: pretty`, never `max-w-prose` or another isolated cap, which makes a
short sentence wrap early and strand one word. `measure-long` (72ch) is only
for long-form prose (Docs body) and centered empty states. Copy budget: page
intro about twelve words or fewer, helper one or two short sentences, labels
before sentences. Safety notices (one-time secret, destructive, read-only,
stale) stay visible but short.

## Shared primitives worth knowing before adding UI

| Component | Rule it encodes |
|---|---|
| `components/common/RuntimeTag.vue` | The one place a runtime is drawn. Renders the mark **icon-only** with the word in the accessible name and tooltip: in a dense list the glyph resolves faster than the text, and the set is two items wide, stable, and has marks operators already know. Pass `withLabel` where the operator is *choosing* a runtime rather than recognising one. Icon-only is deliberately **not** applied to status, which keeps its word. |
| `components/layout/BrandLockup.vue` | One logo + wordmark lockup, used by both the mobile top bar and the drawer header so the two cannot drift apart. |
| `composables/useMenuFocus.js` | Shared focus handling for menu-style popovers. |
| `components/common/Popover.vue` | Keyboard activation enters the first enabled desktop menu control; Escape from trigger or panel restores trigger focus. Pointer-outside dismissal preserves destination focus. Mobile focus belongs to Drawer. |
| `components/common/FilterSelect.vue` | The **only** picker. There are no native `<select>`s left and `test/responsive.test.js` fails the build if one comes back: a `<select>` opens the OS wheel on a phone while everything beside it opens a sheet. Three shapes — a filter chip (default), `wide` for a form field, `bare` for a dense inline bar. An option with `header: true` is a group heading. |
| `components/common/Button.vue` | `variant` covers primary / secondary / danger / ghost / chip. The `danger` fill uses `--color-danger-solid`, which is darker than `--color-danger`: white on the lighter red measures 3.76:1 and misses AA. Use the lighter red for text, borders and tints; the solid one only behind white text. |

**`text-link` for inline links, never `text-primary`**, which is for icons and
fills. The token exists because the brand violet fails as text on the night
canvas (2.25:1). That reasoning *inverts* by day: `#553F83` measures 8.08:1 on
paper and passes, while the night link value `#8b7bd8` measures 3.31:1 and fails.
So `--color-link` is lighter than the brand at night and darker by day, meeting
the same legibility floor from opposite sides. Use the token; do not re-derive
which violet is correct.

## Non-obvious

- The policy list shows an attachment count only for the open policy after its
  own fresh read. Typed Permissions URLs treat canonical UUID-shaped segments
  as IDs; use Functions → Permissions for an exact link to a UUID-shaped name.

- Managed editor secret writes leave the function inactive. Close Secrets and
  choose **Install configuration**, then **Review permissions**. The editor
  installs only from the exact successor acknowledged by that write, not from
  a fresh guess; an install conflict clears the action and asks for a reload.
  The receipt does not survive leaving the editor. A verified settings/env
  publication uses the same exact install flow after a rejected submission or
  failed build; a manual code retry does not repeat the settings PUT. While
  the build is pending or unverified, no configuration install is shown.
  A verified successful build replaces the receipt with its own install action.

- Editor managed rollback promotes an exact deployment ID without restoring
  configuration. A verified inactive, review-required response offers explicit
  installation in the existing result strip; navigation invalidates pending
  confirmation and response handling. Legacy rollback still restores its snapshot.

- Cron descriptions are advisory: `cronDescription.js` spells out known aliases
  and exact whole-second `@every` intervals. Complex durations/time-zone prefixes
  retain literal copy pending server validation; the backend remains authoritative.

- CronJobs keeps authority separate from Enabled. Staged management requires the
  server's advisory admin capability plus a current snapshot and inspected string
  revisions, but server commit-time checks remain authoritative. A 409 or failed
  refresh retains errors and marks the snapshot stale; no automatic CAS retry or
  implicit resume occurs. Request ownership ends on deactivation/unmount.

- `HistoryInspector` is opt-in through the Jobs/Cron `historyEnabled` prop and
  `history-controls.html`, never production routing. Reads have abortable
  sequence/lifetime ownership; serialized mutations have an independent lane
  and remain pending across deactivation without publishing late acknowledgments.
  Failed changes retain drafts per exact archive kind/UUID and invalidate both
  inspection and capacity. Only a correlated refresh restores freshness; new
  confirmation is still required. ADMIN capability is advisory. No old payload,
  executable archive, automatic name binding or permission grant is introduced.

- **The staged Permissions page is not its future request controller.** Preserve
  owner-scoped response ordering; never publish a stale response as a save
  acknowledgement. Set `saving` false before supplying a fresh successful
  snapshot, and deliver a terminal error before any subsequent refresh result.
  Matching snapshots received in flight retain the draft and original CAS
  expectations. The page keeps an owner-lifetime revision high-water mark,
  including across Discard; older responses deny Save and Review. The future
  controller must correlate results and reject stale successes and failures.
  Builder scope/context changes never silently broaden resources or drop
  selected actions. Blank Prefix is not Every key; unsupported foreign cron
  callers/targets remain inspectable but cannot be newly authored by the wizard.

- **Touch expansion is not row spacing.** Compact standalone controls use a
  centered 44px pseudo-element target; its absolute positioning is relative to
  the padding box, so adding negative insets to the border box overcounts.
  Stacked picker/navigation rows use `touch-expand-row` and actual 44px coarse
  height, never outward extensions that intercept a neighboring row.

- **SDK access is an explicit function setting**, separate from `network_mode`.
  Editor Settings defaults `sdk` to false, preserves it through dirty/discard,
  Reset, deploy, and rollback, and disables the checkbox in View. Only explicit
  selection of a template marked `requiresSDK` enables it automatically; loading
  source or pasting SDK imports must not grant access. Reset on an existing
  function restores the loaded/deployed baseline without clearing its identity.

- Dev proxy: `vite.config.js` proxies `/api` and `/auth` to `http://localhost:8443`. Direct `/fn/`, `/webhook/`, and `/metrics` calls in dev must be made to `:8443` directly — they are not proxied through Vite.
- `src/stores/events.js` opens a persistent SSE connection on mount and reconnects automatically on drop. Dashboard widgets subscribe to this store — they do not open their own connections.
- **A view scoped to a route param takes it as a prop (`props: true`), never from `useRoute()`.** `Layout.vue` wraps the router-view in `<keep-alive>`, so leaving a page *deactivates* it rather than unmounting it: `useRoute()` keeps updating underneath a view that is no longer on screen, and a `watch` on `route.params` there fires for somebody else's navigation. Vue does not patch a cached instance's props, so a route prop is inert while the view is away and re-syncs when it comes back — one `watch(() => props.x, load, { immediate: true })` then covers both the initial mount and a param change, and nothing else. This is why a cached `Editor.vue` used to wipe an unsaved buffer on the way to `/docs`. The same rule governs global listeners: bind them in `onActivated` / `onDeactivated` (plus `onBeforeUnmount`, which `onDeactivated` does **not** cover when keep-alive evicts at `:max`), not `onMounted` — a deactivated `Editor.vue` was still handling the window-level `orva:deploy` that Cmd/Ctrl-S dispatches from any `/functions/…` path. `KVStore.vue` and `FunctionDiff.vue` still read `useRoute()`. `KVStore.vue` at least re-reads on `onActivated`, so it is wrong only when one param route replaces another with no page in between; `FunctionDiff.vue` resolves its function in `onMounted` alone, so a cached instance keeps the *previous* function's record and its Rollback acts on it.
- All AI prompt and clipboard operations (`aiPrompts.js`) are purely client-side — no source code is sent over the network.
- `stores/testbench.js` invokes the function directly at `/fn/<id>` via `invokeFunctionFull` (the `fnClient` in `src/api/client.js`, baseURL `/fn`) so method/path/headers/body round-trip exactly. `fnClient`'s request interceptor still injects the `X-Orva-API-Key` header, and all `/fn/` traffic passes through the backend proxy, so auth + execution capture still apply. (Note `/fn/` is NOT under `/api/v1`, so it needs the separate client.)
- **Function logs reach the dashboard only through the execution id.** The store reads `X-Orva-Execution-ID` off the invoke response and then fetches `/executions/{id}/logs`; skip that header and there is no other path to the output. The response carries two streams and they are different things: `stderr` is `console.log`/`print` (the adapters reroute stdout because stdout carries the framed protocol response), and `log_entries` is `orva.log.*`, which the proxy parses out of stderr server-side into structured rows. Render both or half the output vanishes.
- **AI streaming reactivity (load-bearing):** `stores/ai.js` tracks the streaming assistant message by **index** (`curIdx`) and writes every delta back through the reactive array via `patchAssistant()` (rebuilds `parts` immutably, then `timeline.value[curIdx] = next`). Never hold a raw object reference and mutate `parts[i].text +=` — Vue 3 tracks the array proxy, not the raw ref, so per-token mutations silently fail to re-render. The same index-write rule applies to `tool_result` frames.
- **One-time credentials in Chat are memory-only:** the server stores a placeholder; `stores/ai.js` keeps the live `tool_result` value (frame flag `one_time`) in an in-memory map keyed by conversation + tool call, merges it back in `refreshActive` (the post-turn refresh would otherwise replace it), and drops it on reload, conversation switch (synchronously, before the destination loads), leaving the view (`setChatVisible(false)` from `onDeactivated`/`onUnmounted`) or `dismissOneTime`. A `one_time` frame that arrives while Chat is hidden or from a superseded stream (`stop()` bumps the stream generation) is stored as the placeholder and never enters the map. Never persist it to `localStorage`/`sessionStorage`.
- **AI markdown rendering:** `MessagePart.vue` splits markdown into ordered segments so top-level fenced code becomes a real `<CodeBlock>` while prose stays HTML; parsing is throttled to ~12/s (leading + trailing edge) during streaming. Tables inherit the body font size (no shrink) so tabular output matches prose; the system prompt steers the model toward prose/bullets and reserves tables for genuinely tabular data.
