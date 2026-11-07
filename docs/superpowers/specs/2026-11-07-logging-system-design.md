# RelayWarden Logging System

**Status:** Approved design
**Date:** 2026-11-07

## Intent

Make RelayWarden diagnosable from two places:

1. CPA process logs, for Docker and server operators.
2. RelayWarden management UI, for interactive diagnosis.

The logging system must explain plugin lifecycle, request interception, protocol selection, compression hits, compression skips, management API failures, and browser-side `Failed fetch` errors without exposing request content or credentials.

## Goals

- Show one consistent structured event in CPA process logs and the RelayWarden UI ring buffer.
- Let operators select `off`, `error`, `warn`, `info`, or `debug` verbosity.
- Explain why a request was not compressed.
- Keep request processing fail-open and non-blocking on stdout backpressure.
- Keep bounded memory usage and no disk persistence.
- Keep browser-side management failures visible even when no request reaches the plugin.
- Support configuration hot reload through CPA `plugin.reconfigure`.

## Non-goals

- Persisting logs across process restarts.
- Logging request bodies, tool output, prompts, response content, headers, API keys, or bearer tokens.
- Sending browser diagnostics back to the plugin.
- Adding WebSocket or SSE transport.
- Replacing CPA's global logger.
- Turning guard observations into automatic remediation.

## Configuration

Add a `logging` object under `plugins.configs.relaywarden`:

```yaml
logging:
  level: info
  max_entries: 1000
  max_message_bytes: 2048
```

Defaults:

- `level`: `info`.
- `max_entries`: `1000`.
- `max_message_bytes`: `2048`.

Validation:

- Accepted levels: `off`, `error`, `warn`, `info`, `debug`.
- `max_entries` is clamped to `100..10000`.
- `max_message_bytes` is clamped to `256..16384`.
- A value of `0` selects the default.
- An invalid level rejects the configuration reload and preserves the previous configuration.
- Registration metadata exposes `logging` as a plugin config object.

Logging configuration is independent from `metrics.enabled`. Disabling metrics does not disable diagnostic logs.

## Level semantics

Configured level is a threshold:

| Configured level | Emitted levels |
|---|---|
| `off` | none |
| `error` | error |
| `warn` | warn, error |
| `info` | info, warn, error |
| `debug` | debug, info, warn, error |

`off` disables event creation, ring insertion, and process output. Logger health counters remain available in the status response and are not emitted recursively.

## Event taxonomy

Event names use lowercase dot-separated identifiers:

- `plugin.loaded`
- `plugin.reconfigured`
- `plugin.shutdown`
- `config.invalid`
- `request.intercepted`
- `request.format`
- `compression.applied`
- `compression.skipped`
- `guard.signal`
- `management.request`
- `management.error`
- `logger.dropped`
- `logger.format_error`
- `logger.stdout_error`

Level assignment:

- `error`: plugin or management handling failure, logger output failure.
- `warn`: invalid config, compression skip, logger drop.
- `info`: lifecycle, request summary, protocol decision, compression applied.
- `debug`: successful management requests, detailed decision fields, elapsed time.

`management.request` is debug-only. `management.error` uses warn or error according to failure severity.

## Compression skip reasons

Each intercepted request emits at most one primary skip reason. Stable reason values are:

- `disabled`
- `unsupported_format`
- `protocol_disabled`
- `empty_body`
- `invalid_body`
- `missing_tool_output`
- `tail_only`
- `below_min_bytes`
- `above_max_bytes`
- `marker_present`
- `filter_disabled`
- `mode_rejected`
- `filter_error`
- `no_reduction`
- `unsafe_output`

A successful rewrite emits `compression.applied`. Shadow mode is not a skip; it emits `compression.applied` with `fields.shadow=true` and records measured output without replacing the request body.

Malformed or unsupported payloads remain fail-open. The logger records `invalid_body` or `filter_error` without changing request behavior.

## Event schema

Every event has this JSON shape in the API:

```json
{
  "seq": 42,
  "time": "2026-11-07T08:00:00.123456Z",
  "level": "warn",
  "event": "compression.skipped",
  "request_id": "req-1",
  "trace_id": "trace-1",
  "model": "mock-model",
  "source_format": "openai",
  "to_format": "",
  "fields": {
    "reason": "tail_only"
  }
}
```

Rules:

- `seq` is a monotonically increasing `uint64` per plugin process.
- `time` is UTC RFC3339Nano.
- Optional string fields are omitted when empty.
- `fields` contains only event-specific allowlisted numbers, booleans, and enum strings.
- No arbitrary metadata is copied into `fields`.
- `model` comes from the request model field.
- Both source and destination formats are recorded when available.
- `request_id` and `trace_id` come from the CPA plugin request structure.

## Privacy

Never log:

- request or response bodies;
- tool output or prompt text;
- API keys or bearer tokens;
- `Authorization` or other credential headers;
- arbitrary request headers or metadata.

For routing events, `auth_id` is represented by a short base32 HMAC using a process-random 32-byte salt. The salt is regenerated on every plugin process start, so the identifier is not stable across restarts. If random salt generation fails, omit the auth identifier and continue loading the plugin.

Existing Guard and webhook logging must use the centralized logger so raw auth identifiers are not emitted by RelayWarden logs.

## Storage and output

Each `pluginState` owns one logger instance. The logger contains:

- an in-memory ring buffer capped by `max_entries`;
- a non-blocking stdout/stderr output queue with capacity `256`;
- cumulative `evicted`, `dropped`, `format_errors`, and `stdout_errors` counters.

The ring buffer is written under a short mutex. API reads use a snapshot. Ring eviction increments `evicted`.

Process output uses a package-private standard-library logger writing to CPA's process log stream with prefix `[relaywarden]`. The output is one line per event and contains the same structured fields. Output writes must expose errors to the logger health counter without modifying CPA's global logger.

The output queue is non-blocking:

1. Evict the oldest queued debug event when full.
2. Otherwise evict the oldest info event.
3. If no lower-level event exists, drop the new event and increment `dropped`.

Requests never wait for stdout queue capacity. Logger failures never change request behavior.

`max_message_bytes` limits the serialized process-log event. Truncation must preserve a valid event shape and replace oversized optional fields with an explicit truncation marker; request content is never used as a field.

## Lifecycle

- `plugin.register` creates the logger and process salt.
- Successful configuration emits `plugin.loaded`.
- `plugin.reconfigure` keeps the logger, ring, sequence, counters, and salt; applies the new level and limits immediately.
- Shrinking `max_entries` evicts oldest entries immediately.
- `plugin.shutdown` stops new event creation and waits at most `100 ms` to drain the output queue; later events are silently discarded.
- Tests that replace plugin state close the previous logger first.
- Clearing logs removes ring entries only; it does not reset sequence, eviction, drop, format-error, or stdout-error counters.
- A clear operation is atomic with respect to concurrent additions: events added after the clear cannot be removed by the clear and have a sequence greater than the clear boundary.

## Management API

Routes remain protected by CPA management authentication:

```text
GET  /v0/management/relaywarden/logs?limit=100&level=warn&event=compression
POST /v0/management/relaywarden/logs/clear
```

`GET /logs` returns:

```json
{
  "logs": [],
  "oldest_seq": 1,
  "newest_seq": 42,
  "evicted": 0,
  "dropped": 0,
  "format_errors": 0,
  "stdout_errors": 0
}
```

- Results are newest first.
- `limit` must be numeric and at least `1`; invalid values return `400`; values above `1000` use `1000`.
- `level=warn` includes warn and error events.
- `event=compression` matches `compression.*`.
- Level and event query values are lowercase and exact after normalization.
- Invalid level or event values return `400`.
- `POST /logs/clear` returns `204 No Content`.

## UI behavior

Add an independent Logs page to the existing tab navigation. It provides:

- level filter;
- event/category filter;
- manual refresh;
- automatic refresh using the existing `ui.poll_interval_ms`, default `2000 ms`;
- clear button;
- visible logger health counters;
- newest-first event rows with timestamp, level, event, identity fields, and safe fields.

The Logs page fetches logs only while active. Manual refresh shares an in-flight request guard with polling so stale responses cannot overwrite newer data. A successful clear immediately clears the visible list and then refreshes counters.

The top-level UI keeps the last 20 client-side errors in memory. It records network exceptions and non-2xx API responses with only path, method, status, time, and a short error message. Query strings are removed. Errors do not use `localStorage`, are cleared on page reload, and are never sent back to the plugin. Failures from the logs endpoint itself are shown locally and do not recursively create server log events.

## Testing and acceptance

Tests must cover:

- config defaults, bounds, invalid level, and reload preservation;
- registration metadata and logger lifecycle;
- all event level thresholds;
- plugin load, reconfigure, shutdown;
- compression applied and every skip reason;
- request and trace identity fields;
- auth identifier hashing and secret redaction;
- ring capacity and eviction;
- stdout queue capacity, priority eviction, and drop counters;
- concurrent writers and atomic clear;
- API query filters, limits, invalid parameters, and clear response;
- UI log rendering, filtering, clear, polling, and client-side Failed fetch display;
- `go test ./...`, `gofmt -l .`, and `go vet ./...`.

The original diagnosis scenario is accepted when a tool-output request produces either `compression.applied` or a precise `compression.skipped` reason in both CPA process logs and the Logs page, without exposing credentials or request content.
