package logging

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Kyresn/relaywarden/internal/config"
)

func testConfig() config.LoggingConfig {
	return config.LoggingConfig{Level: "debug", MaxEntries: 100, MaxMessageBytes: 256}
}

func event(level Level, name string) Event {
	return Event{Level: level, Event: name, Model: "mock-model", Fields: map[string]any{"reason": "tail_only"}}
}

func TestLoggerThresholdAndSnapshot(t *testing.T) {
	l := NewWithWriter(testConfig(), &bytes.Buffer{})
	defer l.Close(context.Background())
	l.Emit(event(LevelDebug, "debug.event"))
	l.Emit(event(LevelInfo, "info.event"))
	l.Emit(event(LevelWarn, "compression.skipped"))
	l.Emit(event(LevelError, "management.error"))

	s := l.Snapshot(10, "warn", "")
	if len(s.Logs) != 2 || s.Logs[0].Event != "management.error" || s.Logs[1].Event != "compression.skipped" {
		t.Fatalf("snapshot = %+v", s.Logs)
	}
	if s.Logs[0].Seq <= s.Logs[1].Seq {
		t.Fatalf("logs are not newest first: %+v", s.Logs)
	}
	if s.OldestSeq != 1 || s.NewestSeq != 4 {
		t.Fatalf("sequence bounds = %d..%d", s.OldestSeq, s.NewestSeq)
	}
}

func TestLoggerRingEvictsAndClearPreservesSequence(t *testing.T) {
	l := NewWithWriter(testConfig(), &bytes.Buffer{})
	defer l.Close(context.Background())
	for i := 0; i < 105; i++ {
		l.Emit(event(LevelInfo, fmt.Sprintf("event.%d", i)))
	}
	s := l.Snapshot(200, "", "")
	if len(s.Logs) != 100 || s.Evicted != 5 || s.Logs[0].Seq != 105 {
		t.Fatalf("ring snapshot = %+v", s)
	}
	l.Clear()
	l.Emit(event(LevelInfo, "after.clear"))
	s = l.Snapshot(10, "", "")
	if len(s.Logs) != 1 || s.Logs[0].Seq != 106 || s.Evicted != 5 {
		t.Fatalf("after clear = %+v", s)
	}
}

func TestLoggerFiltersEventPrefixAndRedactsFields(t *testing.T) {
	l := NewWithWriter(testConfig(), &bytes.Buffer{})
	defer l.Close(context.Background())
	l.Emit(Event{Level: LevelInfo, Event: "compression.applied", Fields: map[string]any{
		"filter": "grep", "before": 100, "body": "secret output", "authorization": "Bearer secret",
	}})
	l.Emit(event(LevelWarn, "management.error"))
	s := l.Snapshot(10, "info", "compression")
	if len(s.Logs) != 1 || s.Logs[0].Event != "compression.applied" {
		t.Fatalf("filtered logs = %+v", s.Logs)
	}
	if _, ok := s.Logs[0].Fields["body"]; ok {
		t.Fatal("body field leaked")
	}
	if _, ok := s.Logs[0].Fields["authorization"]; ok {
		t.Fatal("authorization field leaked")
	}
}

func TestLoggerAuthHashDoesNotExposeInput(t *testing.T) {
	l := NewWithWriter(testConfig(), &bytes.Buffer{})
	defer l.Close(context.Background())
	got := l.HashAuthID("account@example.com.json")
	if got == "" || strings.Contains(got, "account") || strings.Contains(got, "example") {
		t.Fatalf("auth hash = %q", got)
	}
	if got == l.HashAuthID("other.json") {
		t.Fatal("different auth IDs have same hash")
	}
}

func TestLoggerConcurrentEmitAndClear(t *testing.T) {
	l := NewWithWriter(config.LoggingConfig{Level: "info", MaxEntries: 1000, MaxMessageBytes: 2048}, &bytes.Buffer{})
	defer l.Close(context.Background())
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < 100; j++ {
				l.Emit(event(LevelInfo, "request.intercepted"))
				_ = l.Snapshot(10, "", "")
			}
		}()
	}
	wg.Add(1)
	go func() {
		defer wg.Done()
		for i := 0; i < 20; i++ {
			l.Clear()
		}
	}()
	wg.Wait()
	if s := l.Snapshot(10, "", ""); len(s.Logs) > 1000 {
		t.Fatalf("ring exceeded limit: %d", len(s.Logs))
	}
}

func TestLoggerOutputIsBoundedJSON(t *testing.T) {
	var out bytes.Buffer
	l := NewWithWriter(config.LoggingConfig{Level: "info", MaxEntries: 100, MaxMessageBytes: 256}, &out)
	l.Emit(Event{Level: LevelInfo, Event: "request.intercepted", RequestID: strings.Repeat("r", 1000), Fields: map[string]any{"filter": "grep"}})
	if err := l.Close(context.Background()); err != nil {
		t.Fatal(err)
	}
	line := strings.TrimSpace(out.String())
	line = strings.TrimPrefix(line, "[relaywarden] ")
	if len(line) > 256 {
		t.Fatalf("output length = %d", len(line))
	}
	var decoded map[string]any
	if err := json.Unmarshal([]byte(line), &decoded); err != nil {
		t.Fatalf("invalid output JSON: %v", err)
	}
}

func TestLoggerOffDoesNotStoreEvents(t *testing.T) {
	l := NewWithWriter(config.LoggingConfig{Level: "off", MaxEntries: 100, MaxMessageBytes: 2048}, &bytes.Buffer{})
	defer l.Close(context.Background())
	l.Emit(event(LevelError, "management.error"))
	if s := l.Snapshot(10, "", ""); len(s.Logs) != 0 {
		t.Fatalf("off snapshot = %+v", s.Logs)
	}
}

func TestLoggerCloseIsBounded(t *testing.T) {
	l := NewWithWriter(testConfig(), &bytes.Buffer{})
	l.Emit(event(LevelInfo, "plugin.shutdown"))
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if err := l.Close(ctx); err != nil {
		t.Fatal(err)
	}
}
