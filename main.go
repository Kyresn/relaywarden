package main

/*
#include <stdint.h>
#include <stdlib.h>

typedef struct {
	void* ptr;
	size_t len;
} cliproxy_buffer;

typedef int (*cliproxy_host_call_fn)(void*, const char*, const uint8_t*, size_t, cliproxy_buffer*);
typedef void (*cliproxy_host_free_fn)(void*, size_t);

typedef struct {
	uint32_t abi_version;
	void* host_ctx;
	cliproxy_host_call_fn call;
	cliproxy_host_free_fn free_buffer;
} cliproxy_host_api;

typedef int (*cliproxy_plugin_call_fn)(char*, uint8_t*, size_t, cliproxy_buffer*);
typedef void (*cliproxy_plugin_free_fn)(void*, size_t);
typedef void (*cliproxy_plugin_shutdown_fn)(void);

typedef struct {
	uint32_t abi_version;
	cliproxy_plugin_call_fn call;
	cliproxy_plugin_free_fn free_buffer;
	cliproxy_plugin_shutdown_fn shutdown;
} cliproxy_plugin_api;

extern int cliproxyPluginCall(char*, uint8_t*, size_t, cliproxy_buffer*);
extern void cliproxyPluginFree(void*, size_t);
extern void cliproxyPluginShutdown(void);
*/
import "C"

import (
	"context"
	"embed"
	"encoding/json"
	"io/fs"
	"strings"
	"sync"
	"time"
	"unsafe"

	"github.com/Kyresn/relaywarden/internal/compress"
	"github.com/Kyresn/relaywarden/internal/config"
	"github.com/Kyresn/relaywarden/internal/guard"
	"github.com/Kyresn/relaywarden/internal/logging"
	"github.com/Kyresn/relaywarden/internal/management"
	"github.com/Kyresn/relaywarden/internal/metrics"
	"github.com/Kyresn/relaywarden/internal/protocol"
	"github.com/Kyresn/relaywarden/internal/routing"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginabi"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
)

type envelope struct {
	OK     bool            `json:"ok"`
	Result json.RawMessage `json:"result,omitempty"`
	Error  *envelopeError  `json:"error,omitempty"`
}

type envelopeError struct {
	Code       string `json:"code"`
	Message    string `json:"message"`
	HTTPStatus int    `json:"http_status,omitempty"`
}

type lifecycleRequest struct {
	ConfigYAML    []byte `json:"config_yaml"`
	SchemaVersion uint32 `json:"schema_version"`
}

type registration struct {
	SchemaVersion uint32                 `json:"schema_version"`
	Metadata      pluginapi.Metadata     `json:"metadata"`
	Capabilities  registrationCapability `json:"capabilities"`
}

type registrationCapability struct {
	RequestInterceptor     bool `json:"request_interceptor"`
	RequestLifecyclePlugin bool `json:"request_lifecycle_plugin"`
	ResponseInterceptor    bool `json:"response_interceptor"`
	UsagePlugin            bool `json:"usage_plugin"`
	Scheduler              bool `json:"scheduler"`
	ManagementAPI          bool `json:"management_api"`
}

type pluginState struct {
	mu            sync.Mutex
	cfg           *config.Store
	guard         *guard.Guard
	routing       *routing.Stats
	metrics       *metrics.Store
	logger        *logging.Logger
	started       time.Time
	closed        bool
	schemaVersion uint32
}

var state = &pluginState{started: time.Now(), schemaVersion: 7}

//go:embed web/dist
var webDist embed.FS

var webAssets fs.FS

func init() {
	if sub, err := fs.Sub(webDist, "web/dist"); err == nil {
		webAssets = sub
	}
}

func main() {}

//export cliproxy_plugin_init
func cliproxy_plugin_init(_ *C.cliproxy_host_api, plugin *C.cliproxy_plugin_api) C.int {
	if plugin == nil {
		return 1
	}
	plugin.abi_version = C.uint32_t(pluginabi.ABIVersion)
	plugin.call = C.cliproxy_plugin_call_fn(C.cliproxyPluginCall)
	plugin.free_buffer = C.cliproxy_plugin_free_fn(C.cliproxyPluginFree)
	plugin.shutdown = C.cliproxy_plugin_shutdown_fn(C.cliproxyPluginShutdown)
	return 0
}

//export cliproxyPluginCall
func cliproxyPluginCall(method *C.char, request *C.uint8_t, requestLen C.size_t, response *C.cliproxy_buffer) C.int {
	if response != nil {
		response.ptr = nil
		response.len = 0
	}
	if method == nil {
		writeResponse(response, errorEnvelope("invalid_method", "method is required", 0))
		return 1
	}
	var raw []byte
	if request != nil && requestLen > 0 {
		raw = C.GoBytes(unsafe.Pointer(request), C.int(requestLen))
	}
	out, err := handleMethod(C.GoString(method), raw)
	if err != nil {
		writeResponse(response, errorEnvelope("plugin_error", err.Error(), 0))
		return 1
	}
	writeResponse(response, out)
	return 0
}

//export cliproxyPluginFree
func cliproxyPluginFree(ptr unsafe.Pointer, _ C.size_t) {
	if ptr != nil {
		C.free(ptr)
	}
}

//export cliproxyPluginShutdown
func cliproxyPluginShutdown() {
	state.shutdown()
}

func handleMethod(method string, raw []byte) ([]byte, error) {
	switch method {
	case pluginabi.MethodPluginRegister, pluginabi.MethodPluginReconfigure:
		var req lifecycleRequest
		if len(raw) > 0 {
			if err := json.Unmarshal(raw, &req); err != nil {
				return nil, err
			}
		}
		if err := state.configure(req.ConfigYAML, req.SchemaVersion); err != nil {
			return nil, err
		}
		return okEnvelope(registrationFor(state.currentSchema()))
	case pluginabi.MethodPluginQuiesce:
		return okEnvelope(struct{}{})
	case pluginabi.MethodPluginShutdown:
		state.shutdown()
		return okEnvelope(struct{}{})
	case pluginabi.MethodRequestInterceptBefore:
		var req pluginapi.RequestInterceptRequest
		if err := json.Unmarshal(raw, &req); err != nil {
			return nil, err
		}
		return okEnvelope(state.interceptBefore(req))
	case pluginabi.MethodRequestInterceptAfter:
		var req pluginapi.RequestInterceptRequest
		if err := json.Unmarshal(raw, &req); err != nil {
			return nil, err
		}
		return okEnvelope(state.interceptAfter(req))
	case pluginabi.MethodResponseInterceptAfter:
		var req pluginapi.ResponseInterceptRequest
		if err := json.Unmarshal(raw, &req); err != nil {
			return nil, err
		}
		state.observeResponse(req)
		return okEnvelope(pluginapi.ResponseInterceptResponse{})
	case pluginabi.MethodUsageHandle:
		var rec pluginapi.UsageRecord
		if err := json.Unmarshal(raw, &rec); err != nil {
			return nil, err
		}
		state.observeUsage(rec)
		return okEnvelope(struct{}{})
	case pluginabi.MethodRequestComplete:
		var completion pluginapi.RequestCompletion
		if err := json.Unmarshal(raw, &completion); err != nil {
			return nil, err
		}
		state.complete(completion)
		return okEnvelope(struct{}{})
	case pluginabi.MethodSchedulerPick:
		var req pluginapi.SchedulerPickRequest
		if err := json.Unmarshal(raw, &req); err != nil {
			return nil, err
		}
		return okEnvelope(state.pick(req))
	case pluginabi.MethodManagementRegister:
		return okEnvelope(map[string]any{
			"routes":    management.Routes(),
			"resources": management.Resources(webAssets),
		})
	case pluginabi.MethodManagementHandle:
		var req pluginapi.ManagementRequest
		if err := json.Unmarshal(raw, &req); err != nil {
			return nil, err
		}
		return okEnvelope(management.Handle(req, state.deps()))
	default:
		return errorEnvelope("unknown_method", "unknown method: "+method, 0), nil
	}
}

func (s *pluginState) configure(raw []byte, hostSchema uint32) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	schema := hostSchema
	if schema == 0 || schema > pluginabi.SchemaVersion {
		schema = 7
	}
	s.schemaVersion = schema
	if s.cfg == nil {
		store, err := config.NewStore(raw)
		if err != nil {
			return err
		}
		s.cfg = store
		s.guard = guard.New(store)
		s.routing = routing.New()
		s.metrics = metrics.New()
		s.logger = logging.New(store.Load().Logging)
		s.guard.SetLogger(s.logger)
		s.closed = false
		s.logger.Emit(logging.Event{Level: logging.LevelInfo, Event: "plugin.loaded"})
		return nil
	}
	if err := s.cfg.Update(raw); err != nil {
		if s.logger != nil {
			s.logger.Emit(logging.Event{Level: logging.LevelWarn, Event: "config.invalid", Fields: map[string]any{"reason": "rejected"}})
		}
		return err
	}
	if s.closed || s.guard == nil {
		s.guard = guard.New(s.cfg)
	}
	if s.logger != nil {
		s.guard.SetLogger(s.logger)
	}
	if s.routing == nil {
		s.routing = routing.New()
	}
	if s.metrics == nil {
		s.metrics = metrics.New()
	}
	if s.closed || s.logger == nil {
		if s.logger != nil {
			_ = s.logger.Close(context.Background())
		}
		s.logger = logging.New(s.cfg.Load().Logging)
	} else {
		_ = s.logger.Reconfigure(s.cfg.Load().Logging)
	}
	s.guard.SetLogger(s.logger)
	s.closed = false
	s.logger.Emit(logging.Event{Level: logging.LevelInfo, Event: "plugin.reconfigured"})
	return nil
}

func (s *pluginState) shutdown() {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return
	}
	s.closed = true
	if s.guard != nil {
		s.guard.Close()
	}
	logger := s.logger
	s.mu.Unlock()
	if logger != nil {
		logger.Emit(logging.Event{Level: logging.LevelInfo, Event: "plugin.shutdown"})
		ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
		_ = logger.Close(ctx)
		cancel()
	}
}

func (s *pluginState) deps() management.Deps {
	s.mu.Lock()
	defer s.mu.Unlock()
	return management.Deps{Config: s.cfg, Guard: s.guard, Routing: s.routing, Metrics: s.metrics, Logger: s.logger, Assets: webAssets, Started: s.started}
}

func (s *pluginState) currentSchema() uint32 {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.schemaVersion == 0 {
		return 7
	}
	return s.schemaVersion
}

func (s *pluginState) currentConfig() *config.Config {
	s.mu.Lock()
	cfg := s.cfg
	s.mu.Unlock()
	if cfg == nil {
		return nil
	}
	return cfg.Load()
}

func (s *pluginState) currentLogger() *logging.Logger {
	s.mu.Lock()
	logger := s.logger
	s.mu.Unlock()
	return logger
}

func compressionEnabledFor(cfg *config.Config, format string) bool {
	if cfg == nil || !protocol.Supported(format) {
		return false
	}
	switch strings.ToLower(strings.TrimSpace(format)) {
	case "openai", "chat", "chat-completions":
		return cfg.Compression.Protocols.OpenAIChat
	case "openai-response", "openai-responses", "openai_responses", "responses", "codex":
		return cfg.Compression.Protocols.OpenAIResponses
	case "gemini", "google":
		return cfg.Compression.Protocols.Gemini
	default:
		return false
	}
}

func (s *pluginState) interceptBefore(req pluginapi.RequestInterceptRequest) pluginapi.RequestInterceptResponse {
	cfg := s.currentConfig()
	logger := s.currentLogger()
	if cfg == nil {
		return pluginapi.RequestInterceptResponse{}
	}
	started := time.Now()
	body := req.Body
	if cfg.Guard.Enabled && s.guard != nil {
		if injected := s.guard.Before(req); len(injected) > 0 {
			body = injected
		}
	}
	if logger != nil {
		logger.Emit(requestEvent(req, logging.LevelDebug, "request.format", map[string]any{
			"format_supported": protocol.Supported(req.SourceFormat),
			"protocol_enabled": compressionEnabledFor(cfg, req.SourceFormat),
		}))
	}
	compressionLogged := false
	if !cfg.Compression.Enabled {
		if logger != nil {
			logger.Emit(requestEvent(req, logging.LevelWarn, "compression.skipped", map[string]any{"reason": "disabled"}))
		}
		compressionLogged = true
	} else if !protocol.Supported(req.SourceFormat) {
		if logger != nil {
			logger.Emit(requestEvent(req, logging.LevelWarn, "compression.skipped", map[string]any{"reason": "unsupported_format"}))
		}
		compressionLogged = true
	} else if !compressionEnabledFor(cfg, req.SourceFormat) {
		if logger != nil {
			logger.Emit(requestEvent(req, logging.LevelWarn, "compression.skipped", map[string]any{"reason": "protocol_disabled"}))
		}
		compressionLogged = true
	} else if len(body) == 0 {
		if logger != nil {
			logger.Emit(requestEvent(req, logging.LevelWarn, "compression.skipped", map[string]any{"reason": "empty_body"}))
		}
		compressionLogged = true
	} else {
		if cfg.Metrics.Enabled && s.metrics != nil {
			s.metrics.RecordRequest()
		}
		engine := compress.New(cfg.Compression)
		res, err := protocol.Compress(body, req.SourceFormat, cfg.Compression.TailOnly, cfg.Compression.TailItems, engine.Compress)
		if err != nil {
			if logger != nil {
				logger.Emit(requestEvent(req, logging.LevelWarn, "compression.skipped", map[string]any{"reason": "invalid_body"}))
			}
			compressionLogged = true
		} else if len(res.Hits) > 0 {
			if cfg.Metrics.Enabled && s.metrics != nil {
				s.metrics.Record(req.Model, req.SourceFormat, res, cfg.Compression.Shadow)
			}
			if logger != nil {
				logger.Emit(requestEvent(req, logging.LevelInfo, "compression.applied", map[string]any{
					"filter": res.Hits[0].Filter, "blocks": len(res.Hits), "before": res.Before, "after": res.After, "shadow": cfg.Compression.Shadow,
				}))
			}
			compressionLogged = true
			if !cfg.Compression.Shadow {
				body = res.Body
			}
		} else if logger != nil {
			reason := res.Reason
			if reason == "" {
				reason = "no_reduction"
			}
			logger.Emit(requestEvent(req, logging.LevelWarn, "compression.skipped", map[string]any{"reason": reason}))
			compressionLogged = true
		}
	}
	if !compressionLogged && logger != nil {
		logger.Emit(requestEvent(req, logging.LevelWarn, "compression.skipped", map[string]any{"reason": "no_reduction"}))
	}
	if logger != nil {
		logger.Emit(requestEvent(req, logging.LevelInfo, "request.intercepted", map[string]any{
			"bytes_before": len(req.Body), "bytes_after": len(body), "elapsed_ms": time.Since(started).Milliseconds(),
		}))
	}
	if string(body) == string(req.Body) {
		return pluginapi.RequestInterceptResponse{}
	}
	return pluginapi.RequestInterceptResponse{Body: body}
}

func requestEvent(req pluginapi.RequestInterceptRequest, level logging.Level, name string, fields map[string]any) logging.Event {
	return logging.Event{Level: level, Event: name, RequestID: req.RequestID, TraceID: req.TraceID, Model: req.Model, SourceFormat: req.SourceFormat, ToFormat: req.ToFormat, Fields: fields}
}

func (s *pluginState) interceptAfter(req pluginapi.RequestInterceptRequest) pluginapi.RequestInterceptResponse {
	cfg := s.currentConfig()
	if cfg == nil || !cfg.Guard.Enabled || s.guard == nil {
		return pluginapi.RequestInterceptResponse{}
	}
	if body := s.guard.After(req); len(body) > 0 {
		return pluginapi.RequestInterceptResponse{Body: body}
	}
	return pluginapi.RequestInterceptResponse{}
}

func (s *pluginState) observeResponse(req pluginapi.ResponseInterceptRequest) {
	if s.guard != nil {
		s.guard.ObserveResponse(req)
	}
}

func (s *pluginState) observeUsage(rec pluginapi.UsageRecord) {
	cfg := s.currentConfig()
	if s.guard != nil {
		s.guard.ObserveUsage(rec)
	}
	if cfg != nil && s.routing != nil {
		s.routing.Observe(rec, &cfg.Routing)
	}
}

func (s *pluginState) complete(completion pluginapi.RequestCompletion) {
	if s.guard != nil {
		s.guard.Complete(completion.RequestID)
	}
}

func (s *pluginState) pick(req pluginapi.SchedulerPickRequest) pluginapi.SchedulerPickResponse {
	cfg := s.currentConfig()
	if cfg == nil || s.routing == nil {
		return pluginapi.SchedulerPickResponse{Handled: false}
	}
	authID, ok := s.routing.Pick(req, &cfg.Routing)
	if !ok || authID == "" {
		return pluginapi.SchedulerPickResponse{Handled: false}
	}
	return pluginapi.SchedulerPickResponse{AuthID: authID, Handled: true}
}

func registrationFor(schemaVersion uint32) registration {
	return registration{
		SchemaVersion: schemaVersion,
		Metadata: pluginapi.Metadata{
			Name:             "RelayWarden",
			Version:          guard.Version,
			Author:           "Kyresn",
			GitHubRepository: "https://github.com/Kyresn/relaywarden",
			ConfigFields: []pluginapi.ConfigField{
				{Name: "enabled", Type: pluginapi.ConfigFieldTypeBoolean, Default: true, Description: "Load the plugin."},
				{Name: "compression", Type: pluginapi.ConfigFieldTypeObject, Description: "Tool-output compression settings and switches."},
				{Name: "guard", Type: pluginapi.ConfigFieldTypeObject, Description: "Fidelity observation and alert settings."},
				{Name: "routing", Type: pluginapi.ConfigFieldTypeObject, Description: "Cache-affinity and latency-aware scheduling."},
				{Name: "metrics", Type: pluginapi.ConfigFieldTypeObject, Description: "In-memory counters and signal retention."},
				{Name: "ui", Type: pluginapi.ConfigFieldTypeObject, Description: "Embedded management UI settings."},
				{Name: "logging", Type: pluginapi.ConfigFieldTypeObject, Description: "Diagnostic log level and bounded in-memory retention."},
			},
		},
		Capabilities: registrationCapability{
			RequestInterceptor:     true,
			RequestLifecyclePlugin: true,
			ResponseInterceptor:    true,
			UsagePlugin:            true,
			Scheduler:              true,
			ManagementAPI:          true,
		},
	}
}

func okEnvelope(v any) ([]byte, error) {
	raw, err := json.Marshal(v)
	if err != nil {
		return nil, err
	}
	return json.Marshal(envelope{OK: true, Result: raw})
}

func errorEnvelope(code, message string, status int) []byte {
	raw, _ := json.Marshal(envelope{OK: false, Error: &envelopeError{Code: code, Message: message, HTTPStatus: status}})
	return raw
}

func writeResponse(response *C.cliproxy_buffer, raw []byte) {
	if response == nil || len(raw) == 0 {
		return
	}
	ptr := C.CBytes(raw)
	if ptr == nil {
		return
	}
	response.ptr = ptr
	response.len = C.size_t(len(raw))
}
