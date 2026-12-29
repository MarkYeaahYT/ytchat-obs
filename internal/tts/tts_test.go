package tts

import (
	"context"
	"runtime"
	"testing"
)

func TestSanitizeText(t *testing.T) {
	got := sanitizeText("  Halo   semua\napa   kabar  ")
	if got != "Halo semua apa kabar" {
		t.Fatalf("unexpected sanitized text: %q", got)
	}
}

func TestSynthesizeWAVOnMac(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("macOS only test")
	}
	data, err := SynthesizeWAV(context.Background(), "Tes suara Bang Yapper")
	if err != nil {
		t.Fatalf("SynthesizeWAV failed: %v", err)
	}
	if len(data) < 44 || string(data[:4]) != "RIFF" {
		t.Fatalf("expected valid WAV header, got %d bytes", len(data))
	}
}

func TestSynthesizeWAVDisabledOnWindows(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("Windows only test")
	}
	if _, err := SynthesizeWAV(context.Background(), "Tes suara Windows"); err == nil {
		t.Fatal("expected error on Windows when native OS fallback is disabled")
	}
}
