package core

import (
	"strings"
	"testing"
)

func TestBuildSilentCLIEnv(t *testing.T) {
	env := BuildSilentCLIEnv([]string{
		"PATH=/usr/bin",
		"SECRET_KEY=secret",
		"NO_UPDATE_NOTIFIER=",
	})
	m := make(map[string]string, len(env))
	for _, entry := range env {
		if k, v, ok := strings.Cut(entry, "="); ok {
			m[k] = v
		}
	}
	if _, leaked := m["SECRET_KEY"]; leaked {
		t.Fatalf("expected sensitive token to be stripped")
	}
	if m["AGY_CLI_DISABLE_AUTO_UPDATE"] != "true" {
		t.Fatalf("AGY_CLI_DISABLE_AUTO_UPDATE = %q, want true", m["AGY_CLI_DISABLE_AUTO_UPDATE"])
	}
	if m["NO_UPDATE_NOTIFIER"] != "1" {
		t.Fatalf("NO_UPDATE_NOTIFIER = %q, want 1", m["NO_UPDATE_NOTIFIER"])
	}

	// Preserve explicit non-empty caller values
	explicit := BuildSilentCLIEnv([]string{
		"AGY_CLI_DISABLE_AUTO_UPDATE=false",
		"NO_UPDATE_NOTIFIER=0",
	})
	em := make(map[string]string, len(explicit))
	for _, entry := range explicit {
		if k, v, ok := strings.Cut(entry, "="); ok {
			em[k] = v
		}
	}
	if em["AGY_CLI_DISABLE_AUTO_UPDATE"] != "false" {
		t.Fatalf("expected explicit AGY_CLI_DISABLE_AUTO_UPDATE=false to be preserved, got %q", em["AGY_CLI_DISABLE_AUTO_UPDATE"])
	}
	if em["NO_UPDATE_NOTIFIER"] != "0" {
		t.Fatalf("expected explicit NO_UPDATE_NOTIFIER=0 to be preserved, got %q", em["NO_UPDATE_NOTIFIER"])
	}
}
