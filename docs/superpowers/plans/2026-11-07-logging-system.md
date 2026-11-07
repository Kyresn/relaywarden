# RelayWarden Logging System Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Add bounded, privacy-safe diagnostic logs visible in CPA process logs and the RelayWarden management UI, with precise compression skip reasons and browser-side `Failed fetch` diagnostics.

**Architecture:** Add a per-`pluginState` logger that owns a bounded in-memory event ring, a non-blocking process-output queue, process-local auth-ID hashing, and health counters. Thread it through configuration, request interception, lifecycle, and management dependencies. Expose authenticated log query/clear routes and add a lazy-polled Logs UI page plus an in-memory client-error panel.

**Tech Stack:** Go 1.27, standard `log`/`crypto`/`sync` packages, existing YAML config normalization, CPA plugin management API, React + TypeScript + Vite, existing UI polling and i18n patterns.

**Spec:** `docs/superpowers/specs/2026-11-07-logging-system-design.md`

## Global Constraints

- Log levels are `off`, `error`, `warn`, `info`, `debug`; configured level is a threshold.
- Default logging config is `level: info`, `max_entries: 1000`, `max_message_bytes: 2048`.
- `max_entries` clamps to `100..10000`; `max_message_bytes` clamps to `256..16384`; zero selects the default.
- Never log request bodies, tool output, prompts, response content, API keys, bearer tokens, authorization headers, arbitrary headers, or arbitrary metadata.
- Auth IDs use a process-random 32-byte HMAC salt and short base32 output; omit auth IDs if salt generation fails.
- Logging is independent from `metrics.enabled` and fail-open for request processing.
- No log persistence across restarts; the ring is bounded and stdout delivery is non-blocking.
- Existing Guard and webhook logs must use the centralized logger so raw auth IDs are not emitted.
- `GET /v0/management/relaywarden/logs` returns newest-first events; `POST /v0/management/relaywarden/logs/clear` returns `204 No Content`.
- UI client errors stay in page memory, retain at most 20 entries, remove query strings, and never upload to the plugin.
- Run `gofmt -l .`, `go test ./...`, and `go vet ./...` before completion.

## Review Focus

- A malformed or unsupported payload must remain unchanged while producing one stable diagnostic reason; test this in Task 3.
- A full stdout queue must never block an interception or reorder a higher-level event behind evicted debug entries; test this in Task 2.
- Reconfigure and shutdown racing with requests must not panic or resurrect an old logger; test this in Task 4.
- A log query with invalid filters, oversized limits, or empty ring must return the documented shape without leaking fields; test this in Task 5.
- A browser-side network failure must be visible locally without recursively calling the failing logs endpoint; test this in Task 6.

---

### Task 1: Add logging configuration and normalization

**Files:**
- Modify: `internal/config/config.go:13-22,130-139,141-200,290-330`
- Test: `internal/config/config_test.go`
- Modify: `main.go:411-418` for registration metadata after config fields exist

**Interfaces:**
- Produces `config.LoggingConfig` with `Level string`, `MaxEntries int`, and `MaxMessageBytes int`.
- `config.Default()` returns `LoggingConfig{Level: "info", MaxEntries: 1000, MaxMessageBytes: 2048}`.
- `Config.Normalize()` validates level and clamps numeric values according to the spec.

- [ ] **Step 1: Write failing config tests**

Add tests for omitted logging defaults, every accepted level, zero selecting defaults, numeric clamping, invalid level rejection, and preservation of existing config values when `Store.Update` rejects an invalid logging level.

- [ ] **Step 2: Run config tests and verify failure**

Run: `go test ./internal/config -run 'Test.*Logging|Test.*Normalize' -count=1`

Expected: FAIL because `LoggingConfig` and `Config.Logging` do not exist.

- [ ] **Step 3: Implement config fields and normalization**

Add YAML/JSON tags, defaults, level validation, and numeric clamping. Keep invalid enum behavior consistent with current normalization: return an error, allowing the store to retain its previous snapshot. Add the `logging` object to `registrationFor` metadata with an object type and diagnostic description.

- [ ] **Step 4: Run config tests and verify pass**

Run: `go test ./internal/config -run 'Test.*Logging|Test.*Normalize' -count=1`

Expected: PASS.

- [ ] **Step 5: Commit**

```bash
git add internal/config/config.go internal/config/config_test.go main.go
git commit -m "feat: add logging configuration"
```

### Task 2: Build the bounded logger core

**Files:**
- Create: `internal/logging/logger.go`
- Test: `internal/logging/logger_test.go`
- Modify: `internal/config/config.go` only if logger-specific config accessors are required by Task 1 interfaces

**Interfaces:**
- `type Level string` with `Off`, `Error`, `Warn`, `Info`, `Debug`.
- `type Event struct` with `Seq uint64`, `Time time.Time`, `Level Level`, `Event string`, optional identity fields, and allowlisted `Fields map[string]any`.
- `type Snapshot struct` with newest-first `Logs []Event`, sequence bounds, `Evicted`, `Dropped`, `FormatErrors`, and `StdoutErrors`.
- `func New(cfg config.LoggingConfig) (*Logger, error)` creates a process-local random HMAC salt.
- `func (l *Logger) Emit(event Event)`, `func (l *Logger) Snapshot(limit int, level, eventPrefix string) Snapshot`, `func (l *Logger) Clear()`, `func (l *Logger) Reconfigure(cfg config.LoggingConfig) error`, and `func (l *Logger) Close(ctx context.Context)`.
- `func (l *Logger) HashAuthID(raw string) string` returns a short base32 HMAC or empty string when no salt is available.

- [ ] **Step 1: Write failing logger tests**

Cover threshold semantics, `off`, monotonically increasing sequence, newest-first snapshots, ring eviction at 1000 entries, `max_message_bytes`, query level threshold and event-prefix filtering, atomic clear, HMAC non-plaintext output, no secret/body fields, concurrent emit/snapshot/clear, queue capacity 256, debug/info eviction priority, drop counters, and bounded close drain.

- [ ] **Step 2: Run logger tests and verify failure**

Run: `go test ./internal/logging -count=1`

Expected: FAIL because the package and logger interfaces do not exist.

- [ ] **Step 3: Implement event ring and output queue**

Use a short mutex for ring state and counters. Assign sequence under the same lock. Keep stdout delivery in a worker goroutine with a 256-entry bounded queue. Never wait for queue capacity from `Emit`. Evict queued debug before info; otherwise drop the new event. Use a package-private `log.Logger` writing to the CPA process log stream with `[relaywarden]` prefix, while retaining write errors in `StdoutErrors`.

- [ ] **Step 4: Implement privacy and serialization rules**

Serialize only the fixed event schema and allowlisted scalar fields. Enforce the message byte cap without including body-like data. Generate a 32-byte `crypto/rand` salt; omit auth hashes if generation fails. Ensure logger failures cannot panic callers.

- [ ] **Step 5: Run logger tests and verify pass**

Run: `go test ./internal/logging -count=1`

Expected: PASS.

- [ ] **Step 6: Commit**

```bash
git add internal/logging/logger.go internal/logging/logger_test.go
git commit -m "feat: add bounded diagnostic logger"
```

### Task 3: Add stable compression decision diagnostics

**Files:**
- Modify: `internal/compress/compress.go:18-69`
- Modify: `internal/protocol/walk.go:14-75,77-380`
- Test: `internal/compress/compress_test.go`
- Test: `internal/protocol/walk_test.go`

**Interfaces:**
- Add a diagnostic decision type preserving the current `Compressor` compatibility API: `type Decision struct { Out string; Filter string; OK bool; Reason string }`.
- Add `func (e *Engine) CompressDecision(text string) Decision`; keep `Compress(text) (string, string, bool)` as a compatibility wrapper.
- Add `func CompressDiagnostic(body []byte, format string, tailOnly bool, tailItems int, fn DiagnosticCompressor) (Result, error)` while keeping `Compress` behavior unchanged for existing callers.
- Extend `protocol.Result` with one stable `SkipReason string` and preserve existing `Hits`, `Before`, `After`, and fail-open body behavior.

- [ ] **Step 1: Write failing diagnostic tests**

Test all approved reasons: disabled, unsupported format, protocol disabled, empty body, invalid body, missing tool output, tail-only exclusion, below/above size limits, marker present, filter disabled, mode rejected, filter error, no reduction, and unsafe output. Assert that successful compression emits no skip reason and preserves the original body only on fail-open paths.

- [ ] **Step 2: Run compression/protocol tests and verify failure**

Run: `go test ./internal/compress ./internal/protocol -count=1`

Expected: FAIL because diagnostic decisions and `SkipReason` do not exist.

- [ ] **Step 3: Implement compressor decisions**

Refactor the filter decision path so it records one primary reason per text blob without changing the existing safe output rules. Keep the old three-return method as a wrapper so management preview and existing tests remain compatible.

- [ ] **Step 4: Implement protocol-level reason propagation**

Have the diagnostic walker distinguish unsupported format, invalid/missing expected shape, no tool output, tail exclusion, and filter-level decisions. If multiple blobs are skipped, retain the first stable request-level primary reason; successful hits continue to populate `Result.Hits` normally.

- [ ] **Step 5: Run tests and verify pass**

Run: `go test ./internal/compress ./internal/protocol -count=1`

Expected: PASS.

- [ ] **Step 6: Commit**

```bash
git add internal/compress/compress.go internal/compress/compress_test.go internal/protocol/walk.go internal/protocol/walk_test.go
git commit -m "feat: expose compression decision reasons"
```

### Task 4: Integrate logger with plugin lifecycle and request paths

**Files:**
- Modify: `main.go:90-110,159-181,237-289,310-418,487-518`
- Modify: `internal/guard/guard.go:486-489`
- Modify: `internal/guard/webhook.go:92-110`
- Modify: `internal/management/management.go` dependencies and status response
- Test: `main_test.go`
- Test: `internal/guard/guard_test.go`

**Interfaces:**
- Extend `pluginState` with `logger *logging.Logger`.
- Extend `management.Deps` with `Logger *logging.Logger`.
- Add lifecycle-safe logger accessors on `pluginState` without exposing mutable internals.
- Emit events using exact taxonomy from the spec.

- [ ] **Step 1: Write failing integration tests**

Add tests for plugin loaded/reconfigured/shutdown events, request summary and source/destination format fields, compression applied, every skip reason reaching the logger, logger independence from metrics, raw auth ID absence from Guard/webhook logs, and concurrent reconfigure/shutdown/request calls.

- [ ] **Step 2: Run integration tests and verify failure**

Run: `go test . ./internal/guard ./internal/management -run 'Test.*Log|Test.*Compress|Test.*Shutdown|Test.*Reconfig' -count=1`

Expected: FAIL because plugin state and dependencies have no logger.

- [ ] **Step 3: Wire logger creation and lifecycle**

Create the logger during successful registration/configuration, preserve it across valid reconfigure, close the old logger when state is replaced or shut down, and pass it through `management.Deps`. Emit lifecycle events at the documented boundaries.

- [ ] **Step 4: Instrument interception decisions**

Log one request summary and one compression decision per intercepted request. Record source and destination formats, request/trace IDs, model, bytes, hit count, filter, shadow, elapsed time at debug, and the primary skip reason. Do not change the request body or response behavior based on logging.

- [ ] **Step 5: Migrate Guard and webhook logging**

Replace direct RelayWarden logging calls with the central logger and pass only allowlisted redacted fields. Preserve existing webhook behavior and fail-open semantics.

- [ ] **Step 6: Run integration tests and verify pass**

Run: `go test . ./internal/guard ./internal/management -run 'Test.*Log|Test.*Compress|Test.*Shutdown|Test.*Reconfig' -count=1`

Expected: PASS.

- [ ] **Step 7: Commit**

```bash
git add main.go internal/guard/guard.go internal/guard/webhook.go internal/management/management.go main_test.go internal/guard/guard_test.go
git commit -m "feat: instrument plugin lifecycle and request decisions"
```

### Task 5: Expose authenticated log management routes

**Files:**
- Modify: `internal/management/management.go:22-98,100-137`
- Modify: `internal/management/management_test.go`
- Test: `internal/management/logs_test.go`

**Interfaces:**
- Add `GET /relaywarden/logs` and `POST /relaywarden/logs/clear` to `management.Routes()`.
- Implement `logs(req, deps) pluginapi.ManagementResponse` and `clearLogs(deps) pluginapi.ManagementResponse` using the logger snapshot/clear interfaces.

- [ ] **Step 1: Write failing management API tests**

Assert newest-first response shape, sequence bounds and health counters, `limit` handling, level threshold filtering, event-prefix filtering, invalid query responses, empty ring behavior, `204` clear response, and that response fields contain no secret or body content.

- [ ] **Step 2: Run management tests and verify failure**

Run: `go test ./internal/management -run 'Test.*Logs' -count=1`

Expected: FAIL because routes and handlers do not exist.

- [ ] **Step 3: Implement routes and handlers**

Normalize lowercase query values, enforce the documented limit rules, return `400` for invalid level/event/limit values, return the exact snapshot JSON shape, and return `204 No Content` for clear. Keep the existing management authentication boundary supplied by CPA.

- [ ] **Step 4: Run management tests and verify pass**

Run: `go test ./internal/management -run 'Test.*Logs' -count=1`

Expected: PASS.

- [ ] **Step 5: Commit**

```bash
git add internal/management/management.go internal/management/management_test.go internal/management/logs_test.go
 git commit -m "feat: expose diagnostic log management API"
```

### Task 6: Add browser-side diagnostic capture and Logs UI

**Files:**
- Create: `web/src/pages/Logs.tsx`
- Modify: `web/src/api.ts:31-86`
- Modify: `web/src/types.ts:113-152`
- Modify: `web/src/App.tsx:1-250`
- Modify: `web/src/i18n.tsx` Chinese and English dictionaries
- Modify: `web/src/styles.css`
- Test: `web/src/pages/Logs.test.tsx` or the repository's established frontend test seam

**Interfaces:**
- Add `LogEvent`, `LogSnapshot`, `ClientError` types matching the management API and local UI rules.
- Add `loadLogs(options)` and `clearLogs()` API functions.
- Add a `LogsPage` component accepting active state, polling interval, and an in-memory client-error list.
- Add a shared API error reporter that receives path/method/status/message but never receives or stores the management key.

- [ ] **Step 1: Write failing frontend tests**

Test event rendering, level/event filters, newest-first rows, clear behavior, empty state, polling only while Logs is active, stale-response suppression, and local capture of network/non-2xx failures with query strings removed.

- [ ] **Step 2: Run frontend tests and verify failure**

Run the repository's configured frontend test command for the new test, or `npm --prefix web run build` if no frontend test runner exists.

Expected: FAIL at the new component/API seam or fail to compile because types and components are absent.

- [ ] **Step 3: Implement typed log API and client-error reporting**

Add authenticated log fetch/clear calls. Ensure logs endpoint failures are reported only to the in-memory client-error list and never recursively sent to the server.

- [ ] **Step 4: Implement Logs page and navigation**

Add the tab, page, filters, refresh, clear control, event fields, health counters, client-error section, empty/loading/error states, and Chinese/English copy. Reuse existing polling and styling patterns; do not add WebSocket/SSE or persistent browser storage.

- [ ] **Step 5: Run frontend verification**

Run: `npm --prefix web run build`

Expected: PASS and emit updated `web/dist` assets for embedding.

- [ ] **Step 6: Commit**

```bash
git add web/src web/dist
 git commit -m "feat: add diagnostic logs page"
```

### Task 7: Update examples and documentation

**Files:**
- Modify: `config.example.yaml`
- Modify: `README.md`
- Modify: `README_CN.md`
- Modify: `docs/ARCHITECTURE.md`
- Modify: `docs/UI.md`

**Interfaces:**
- Document the exact `logging` configuration, level threshold behavior, ring limits, management endpoints, privacy guarantees, and browser-side `Failed fetch` handling.

- [ ] **Step 1: Add documentation checks**

Add or update repository documentation assertions if an existing documentation test seam exists; otherwise define a review checklist in the task and verify every API/config value matches the spec.

- [ ] **Step 2: Update examples and docs**

Show safe configuration with `level: info`, explain `debug`, list stable skip reasons, document no-disk behavior and secret exclusions, and provide redacted curl examples for the two management routes.

- [ ] **Step 3: Verify documentation consistency**

Run: `git diff --check` and search for stale logging claims or unredacted credential examples.

Expected: no whitespace errors, no contradictory log configuration, and no secret material.

- [ ] **Step 4: Commit**

```bash
git add config.example.yaml README.md README_CN.md docs/ARCHITECTURE.md docs/UI.md
git commit -m "docs: document diagnostic logging"
```

### Task 8: Run full verification and local end-to-end diagnosis

**Files:**
- Test: existing Go and web test/build seams; add only focused fixture changes required by earlier tasks.

**Interfaces:**
- Verify the complete path: CPA request interceptor -> logger -> management API -> UI, plus browser-side failed management requests.

- [ ] **Step 1: Run formatting and static checks**

Run: `gofmt -l .` and `go vet ./...`

Expected: no `gofmt` output and no vet errors.

- [ ] **Step 2: Run all Go tests**

Run: `go test ./... -count=1`

Expected: PASS.

- [ ] **Step 3: Build the web UI**

Run: `npm --prefix web run build`

Expected: PASS.

- [ ] **Step 4: Build the shared plugin**

Run on the active platform: `CGO_ENABLED=1 go build -trimpath -buildmode=c-shared -o /tmp/relaywarden-logging-test.dll .`

Expected: shared library builds and contains no test-only artifacts.

- [ ] **Step 5: Run local CPA end-to-end test**

Start a local CPA fixture with a mock OpenAI-compatible upstream, send a long tool-output request, then assert:

- the upstream receives the compressed body;
- the process log contains `[relaywarden]` `compression.applied` or a precise `compression.skipped` reason;
- `GET /v0/management/relaywarden/logs` returns the same event without credentials or body text;
- the UI Logs page displays the event and counters;
- forcing the management endpoint offline shows a local `Failed fetch` entry without a server log recursion.

- [ ] **Step 6: Review the complete diff and commit verification evidence**

Run: `git diff --check`, `git status --short`, and inspect only redacted logs/artifacts. Do not commit secrets, temporary CPA configs, API keys, or generated local runtime state.
