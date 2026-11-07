package config

import "testing"

func TestDefaultsSurvivePartialYAML(t *testing.T) {
	cfg, err := Parse([]byte(`
enabled: true
compression:
  enabled: false
guard:
  enabled: false
`))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Compression.Mode != "balanced" || !cfg.Compression.TailOnly {
		t.Fatalf("compression defaults lost: %+v", cfg.Compression)
	}
	if !cfg.Compression.Filters.GitDiff {
		t.Fatal("filter default lost")
	}
	if !cfg.Guard.Signals.ModelMismatch {
		t.Fatal("signal default lost")
	}
	if cfg.Guard.ObserveOnly != true {
		t.Fatal("observe_only must be locked true")
	}
}

func TestWeightsNormalize(t *testing.T) {
	cfg, err := Parse([]byte(`
routing:
  weights: { ttft: 3, error: 1, degrade: 1 }
`))
	if err != nil {
		t.Fatal(err)
	}
	sum := cfg.Routing.Weights.TTFT + cfg.Routing.Weights.Error + cfg.Routing.Weights.Degrade
	if sum < 0.999 || sum > 1.001 {
		t.Fatalf("weights sum = %v", sum)
	}
}

func TestWebhookRequiresURL(t *testing.T) {
	if _, err := Parse([]byte(`
guard:
  alerts:
    webhook:
      enabled: true
      url: "ftp://example.com/hook"
`)); err == nil {
		t.Fatal("expected invalid webhook error")
	}
}

func TestLoggingDefaultsAndBounds(t *testing.T) {
	cfg, err := Parse([]byte(`logging:
  max_entries: 1
  max_message_bytes: 999999
`))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Logging.Level != "info" || cfg.Logging.MaxEntries != 100 || cfg.Logging.MaxMessageBytes != 16384 {
		t.Fatalf("logging normalization = %+v", cfg.Logging)
	}

	cfg, err = Parse([]byte(`logging:
  level: DEBUG
  max_entries: 0
  max_message_bytes: 0
`))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Logging.Level != "debug" || cfg.Logging.MaxEntries != 1000 || cfg.Logging.MaxMessageBytes != 2048 {
		t.Fatalf("logging defaults = %+v", cfg.Logging)
	}
}

func TestInvalidLoggingLevelRejected(t *testing.T) {
	if _, err := Parse([]byte("logging:\n  level: trace\n")); err == nil {
		t.Fatal("expected logging level error")
	}
}

func TestInvalidEnumsRejected(t *testing.T) {
	if _, err := Parse([]byte("compression:\n  mode: turbo\n")); err == nil {
		t.Fatal("expected mode error")
	}
	if _, err := Parse([]byte("routing:\n  strategy: fastest\n")); err == nil {
		t.Fatal("expected strategy error")
	}
}
