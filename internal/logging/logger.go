// Package logging provides bounded, privacy-safe RelayWarden diagnostics.
package logging

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base32"
	"encoding/json"
	"errors"
	"io"
	stdlog "log"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/Kyresn/relaywarden/internal/config"
)

type Level string

const (
	LevelOff   Level = "off"
	LevelError Level = "error"
	LevelWarn  Level = "warn"
	LevelInfo  Level = "info"
	LevelDebug Level = "debug"
)

type Event struct {
	Seq          uint64         `json:"seq"`
	Time         time.Time      `json:"time"`
	Level        Level          `json:"level"`
	Event        string         `json:"event"`
	RequestID    string         `json:"request_id,omitempty"`
	TraceID      string         `json:"trace_id,omitempty"`
	Model        string         `json:"model,omitempty"`
	SourceFormat string         `json:"source_format,omitempty"`
	ToFormat     string         `json:"to_format,omitempty"`
	Fields       map[string]any `json:"fields,omitempty"`
}

type Snapshot struct {
	Logs         []Event `json:"logs"`
	OldestSeq    uint64  `json:"oldest_seq"`
	NewestSeq    uint64  `json:"newest_seq"`
	Evicted      uint64  `json:"evicted"`
	Dropped      uint64  `json:"dropped"`
	FormatErrors uint64  `json:"format_errors"`
	StdoutErrors uint64  `json:"stdout_errors"`
}

type queuedLine struct {
	level Level
	data  []byte
}

type Logger struct {
	mu             sync.Mutex
	cfg            config.LoggingConfig
	ring           []Event
	seq            uint64
	evicted        uint64
	dropped        uint64
	formatErrors   uint64
	stdoutErrors   uint64
	closed         bool
	salt           [32]byte
	hasSalt        bool
	queueMu        sync.Mutex
	queueCond      *sync.Cond
	queue          []queuedLine
	queueClosing   bool
	queueDone      chan struct{}
	output         *stdlog.Logger
	maxQueueLength int
}

const outputQueueCapacity = 256

func New(cfg config.LoggingConfig) *Logger {
	return NewWithWriter(cfg, os.Stderr)
}

func NewWithWriter(cfg config.LoggingConfig, writer io.Writer) *Logger {
	cfg = normalizeConfig(cfg)
	if writer == nil {
		writer = io.Discard
	}
	l := &Logger{
		cfg:            cfg,
		queueDone:      make(chan struct{}),
		output:         stdlog.New(writer, "[relaywarden] ", 0),
		maxQueueLength: outputQueueCapacity,
	}
	if _, err := rand.Read(l.salt[:]); err == nil {
		l.hasSalt = true
	}
	l.queueCond = sync.NewCond(&l.queueMu)
	go l.outputLoop()
	return l
}

func (l *Logger) Emit(event Event) {
	if l == nil {
		return
	}
	l.mu.Lock()
	if l.closed || !enabled(l.cfg.Level, event.Level) {
		l.mu.Unlock()
		return
	}
	event = normalizeEvent(event)
	event.Seq = l.seq + 1
	l.seq = event.Seq
	if len(l.ring) >= l.cfg.MaxEntries {
		copy(l.ring, l.ring[1:])
		l.ring[len(l.ring)-1] = event
		l.evicted++
	} else {
		l.ring = append(l.ring, event)
	}
	cfg := l.cfg
	l.mu.Unlock()

	line, err := boundedJSON(event, cfg.MaxMessageBytes)
	if err != nil {
		l.mu.Lock()
		l.formatErrors++
		l.mu.Unlock()
		return
	}
	l.enqueue(queuedLine{level: event.Level, data: line})
}

func (l *Logger) Snapshot(limit int, level, eventPrefix string) Snapshot {
	if l == nil {
		return Snapshot{Logs: []Event{}}
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if limit <= 0 || limit > 1000 {
		limit = 1000
	}
	threshold := parseLevel(level)
	logs := make([]Event, 0, min(limit, len(l.ring)))
	for i := len(l.ring) - 1; i >= 0 && len(logs) < limit; i-- {
		e := cloneEvent(l.ring[i])
		if threshold != "" && !enabled(threshold.String(), e.Level) {
			continue
		}
		if eventPrefix != "" && !(e.Event == eventPrefix || strings.HasPrefix(e.Event, eventPrefix+".")) {
			continue
		}
		logs = append(logs, e)
	}
	var oldest, newest uint64
	if len(l.ring) > 0 {
		oldest = l.ring[0].Seq
		newest = l.ring[len(l.ring)-1].Seq
	}
	return Snapshot{Logs: logs, OldestSeq: oldest, NewestSeq: newest, Evicted: l.evicted, Dropped: l.dropped, FormatErrors: l.formatErrors, StdoutErrors: l.stdoutErrors}
}

func (l *Logger) Clear() {
	if l == nil {
		return
	}
	l.mu.Lock()
	l.ring = nil
	l.mu.Unlock()
}

func (l *Logger) Reconfigure(cfg config.LoggingConfig) error {
	cfg = normalizeConfig(cfg)
	if parseLevel(cfg.Level) == "" {
		return errors.New("invalid logging level")
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.closed {
		return nil
	}
	l.cfg = cfg
	if len(l.ring) > cfg.MaxEntries {
		n := len(l.ring) - cfg.MaxEntries
		copy(l.ring, l.ring[n:])
		l.ring = l.ring[:cfg.MaxEntries]
		l.evicted += uint64(n)
	}
	return nil
}

func (l *Logger) Close(ctx context.Context) error {
	if l == nil {
		return nil
	}
	l.mu.Lock()
	l.closed = true
	l.mu.Unlock()
	l.queueMu.Lock()
	if !l.queueClosing {
		l.queueClosing = true
		l.queueCond.Broadcast()
	}
	l.queueMu.Unlock()
	select {
	case <-l.queueDone:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (l *Logger) HashAuthID(raw string) string {
	if l == nil || raw == "" {
		return ""
	}
	l.mu.Lock()
	salt, ok := l.salt, l.hasSalt
	l.mu.Unlock()
	if !ok {
		return ""
	}
	mac := hmac.New(sha256.New, salt[:])
	_, _ = mac.Write([]byte(raw))
	return strings.TrimRight(base32.StdEncoding.WithPadding(base32.NoPadding).EncodeToString(mac.Sum(nil))[:12], "=")
}

func (l *Logger) enqueue(line queuedLine) {
	l.queueMu.Lock()
	if l.queueClosing {
		l.queueMu.Unlock()
		return
	}
	if len(l.queue) < l.maxQueueLength {
		l.queue = append(l.queue, line)
		l.queueCond.Signal()
		l.queueMu.Unlock()
		return
	}
	index := -1
	for i, item := range l.queue {
		if item.level == LevelDebug {
			index = i
			break
		}
	}
	if index < 0 && line.level != LevelDebug {
		for i, item := range l.queue {
			if item.level == LevelInfo {
				index = i
				break
			}
		}
	}
	if index >= 0 {
		copy(l.queue[index:], l.queue[index+1:])
		l.queue[len(l.queue)-1] = line
	}
	l.queueMu.Unlock()
	l.incrementDropped()
}

func (l *Logger) incrementDropped() {
	l.mu.Lock()
	l.dropped++
	l.mu.Unlock()
}

func (l *Logger) outputLoop() {
	defer close(l.queueDone)
	for {
		l.queueMu.Lock()
		for len(l.queue) == 0 && !l.queueClosing {
			l.queueCond.Wait()
		}
		if len(l.queue) == 0 && l.queueClosing {
			l.queueMu.Unlock()
			return
		}
		line := l.queue[0]
		copy(l.queue, l.queue[1:])
		l.queue = l.queue[:len(l.queue)-1]
		l.queueMu.Unlock()
		if err := l.output.Output(2, string(line.data)); err != nil {
			l.mu.Lock()
			l.stdoutErrors++
			l.mu.Unlock()
		}
	}
}

func normalizeConfig(cfg config.LoggingConfig) config.LoggingConfig {
	cfg.Level = strings.ToLower(strings.TrimSpace(cfg.Level))
	if cfg.Level == "" {
		cfg.Level = "info"
	}
	if cfg.MaxEntries == 0 {
		cfg.MaxEntries = 1000
	}
	if cfg.MaxEntries < 100 {
		cfg.MaxEntries = 100
	}
	if cfg.MaxEntries > 10000 {
		cfg.MaxEntries = 10000
	}
	if cfg.MaxMessageBytes == 0 {
		cfg.MaxMessageBytes = 2048
	}
	if cfg.MaxMessageBytes < 256 {
		cfg.MaxMessageBytes = 256
	}
	if cfg.MaxMessageBytes > 16384 {
		cfg.MaxMessageBytes = 16384
	}
	return cfg
}

func normalizeEvent(e Event) Event {
	if e.Time.IsZero() {
		e.Time = time.Now().UTC()
	} else {
		e.Time = e.Time.UTC()
	}
	if parseLevel(e.Level.String()) == "" {
		e.Level = LevelInfo
	}
	e.Event = clip(strings.ToLower(strings.TrimSpace(e.Event)), 96)
	e.RequestID = clip(e.RequestID, 128)
	e.TraceID = clip(e.TraceID, 128)
	e.Model = clip(e.Model, 128)
	e.SourceFormat = clip(e.SourceFormat, 64)
	e.ToFormat = clip(e.ToFormat, 64)
	e.Fields = safeFields(e.Fields)
	return e
}

func (l Level) String() string { return string(l) }

func safeFields(fields map[string]any) map[string]any {
	if len(fields) == 0 {
		return nil
	}
	allowed := map[string]bool{
		"reason": true, "shadow": true, "filter": true, "blocks": true, "before": true, "after": true,
		"bytes_before": true, "bytes_after": true, "elapsed_ms": true, "status": true, "method": true,
		"path": true, "format_supported": true, "protocol_enabled": true, "auth_hash": true, "limit": true,
		"dropped": true, "evicted": true, "truncated": true, "code": true, "severity": true,
	}
	out := make(map[string]any)
	for key, value := range fields {
		if !allowed[key] {
			continue
		}
		switch v := value.(type) {
		case string:
			out[key] = clip(v, 128)
		case bool, int, int64, uint, uint64, float64:
			out[key] = v
		}
	}
	return out
}

func boundedJSON(event Event, maxBytes int) ([]byte, error) {
	candidates := []Event{event}
	minimal := event
	minimal.RequestID, minimal.TraceID, minimal.Model, minimal.SourceFormat, minimal.ToFormat = "", "", "", "", ""
	minimal.Fields = map[string]any{"truncated": true}
	candidates = append(candidates, minimal)
	for _, candidate := range candidates {
		data, err := json.Marshal(candidate)
		if err != nil {
			return nil, err
		}
		if len(data)+1 <= maxBytes {
			return append(data, '\n'), nil
		}
	}
	data, err := json.Marshal(struct {
		Seq   uint64    `json:"seq"`
		Time  time.Time `json:"time"`
		Level Level     `json:"level"`
		Event string    `json:"event"`
	}{event.Seq, event.Time, event.Level, clip(event.Event, 48)})
	if err != nil {
		return nil, err
	}
	return append(data, '\n'), nil
}

func parseLevel(value string) Level {
	switch strings.ToLower(strings.TrimSpace(value)) {
	case "off":
		return LevelOff
	case "error":
		return LevelError
	case "warn":
		return LevelWarn
	case "info":
		return LevelInfo
	case "debug":
		return LevelDebug
	default:
		return ""
	}
}

func enabled(configured string, event Level) bool {
	threshold := parseLevel(configured)
	level := parseLevel(event.String())
	if threshold == "" || threshold == LevelOff || level == "" || level == LevelOff {
		return false
	}
	return rank(level) <= rank(threshold)
}

func rank(level Level) int {
	switch level {
	case LevelError:
		return 1
	case LevelWarn:
		return 2
	case LevelInfo:
		return 3
	case LevelDebug:
		return 4
	default:
		return 0
	}
}

func cloneEvent(e Event) Event {
	e.Fields = safeFields(e.Fields)
	return e
}

func clip(value string, max int) string {
	if len(value) <= max {
		return value
	}
	return value[:max]
}

func min(a, b int) int {
	if a < b {
		return a
	}
	return b
}
