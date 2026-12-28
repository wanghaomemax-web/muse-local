package secrets

import (
	"bytes"
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

func TestRoundTripAndOverwrite(t *testing.T) {
	p := filepath.Join(t.TempDir(), "private", "session.dat")
	for _, value := range []string{"first-secret", "rotated-secret"} {
		if err := WriteFile(p, []byte(value)); err != nil {
			t.Fatal(err)
		}
		got, err := ReadFile(p)
		if err != nil || string(got) != value {
			t.Fatalf("round trip failed %v", err)
		}
		raw, _ := os.ReadFile(p)
		if runtime.GOOS == "windows" && bytes.Contains(raw, []byte(value)) {
			t.Fatal("credential stored without Windows protection")
		}
	}
	if err := RemoveFile(p); err != nil {
		t.Fatal(err)
	}
	if err := RemoveFile(p); err != nil {
		t.Fatal(err)
	}
}

func TestRejectUnknownFormat(t *testing.T) {
	p := filepath.Join(t.TempDir(), "session.dat")
	if err := os.WriteFile(p, []byte("not a credential file"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadFile(p); err == nil {
		t.Fatal("expected format error")
	}
}
