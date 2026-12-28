package main

import (
	"path/filepath"
	"strings"
	"testing"
)

func TestAPIKeyPersists(t *testing.T) {
	t.Setenv("MUSE_API_KEY", "")
	p := filepath.Join(t.TempDir(), "key.dat")
	one, err := loadAPIKey(p)
	if err != nil {
		t.Fatal(err)
	}
	two, err := loadAPIKey(p)
	if err != nil || one != two || len(one) < 64 {
		t.Fatal("API key was not persisted")
	}
}

func TestAPIKeyCharacterValidation(t *testing.T) {
	for _, key := range []string{strings.Repeat("中", 32), strings.Repeat("k", 31) + "\x00", strings.Repeat("k", 31) + "\x7f", strings.Repeat("k", 31) + " "} {
		if validAPIKey(key) {
			t.Fatal("invalid API key accepted")
		}
	}
	if !validAPIKey(strings.Repeat("k", 32)) {
		t.Fatal("valid ASCII key rejected")
	}
}

func TestListenValidation(t *testing.T) {
	for _, value := range []string{"127.0.0.1:http", "0.0.0.0:8317", "localhost:-1", "localhost:65536", ":8317", "127.0.0.1:8x"} {
		if _, _, err := validateListen(value); err == nil {
			t.Fatalf("invalid listener accepted %q", value)
		}
	}
	for _, value := range []string{"127.0.0.1:8317", "localhost:0", "[::1]:8317"} {
		if _, _, err := validateListen(value); err != nil {
			t.Fatalf("valid listener rejected %q", value)
		}
	}
}

func TestEnvironmentKeyValidation(t *testing.T) {
	t.Setenv("MUSE_API_KEY", "weak")
	if _, err := loadAPIKey(filepath.Join(t.TempDir(), "key.dat")); err == nil {
		t.Fatal("weak environment key accepted")
	}
}
