package secret

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestNilAndEmptyStaticYieldNothing(t *testing.T) {
	var s Source
	if v, err := s.Get(context.Background()); v != "" || err != nil {
		t.Errorf("nil Source = %q, %v; want \"\", nil", v, err)
	}
	if Static("") != nil {
		t.Error("Static(\"\") should be nil")
	}
	if v, _ := Static("sk").Get(context.Background()); v != "sk" {
		t.Errorf("Static(sk) = %q", v)
	}
}

func TestCommandTakesFirstLineTrimmed(t *testing.T) {
	v, err := Command([]string{"printf", "  tok-1  \nsecond line\n"}).Get(context.Background())
	if err != nil || v != "tok-1" {
		t.Errorf("got %q, %v; want tok-1", v, err)
	}
}

// A rotating token: the command runs on every Get, so each call sees the
// helper's current value.
func TestCommandRunsEveryTime(t *testing.T) {
	counter := filepath.Join(t.TempDir(), "n")
	src := ShellCommand(`echo x >> "` + counter + `"; wc -l < "` + counter + `"`)
	for want := 1; want <= 3; want++ {
		v, err := src.Get(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		if strings.TrimSpace(v) != string(rune('0'+want)) {
			t.Errorf("call %d got %q", want, v)
		}
	}
}

func TestCommandFailureCarriesStderr(t *testing.T) {
	_, err := ShellCommand("echo locked >&2; exit 3").Get(context.Background())
	if err == nil || !strings.Contains(err.Error(), "locked") {
		t.Errorf("err = %v; want it to contain the command's stderr", err)
	}
}

func TestCommandPrintingNothingFails(t *testing.T) {
	if _, err := Command([]string{"true"}).Get(context.Background()); err == nil {
		t.Error("expected an error for empty output")
	}
}

func TestCommandNotFound(t *testing.T) {
	_, err := Command([]string{filepath.Join(os.TempDir(), "no-such-helper")}).Get(context.Background())
	if err == nil {
		t.Error("expected an error")
	}
}
