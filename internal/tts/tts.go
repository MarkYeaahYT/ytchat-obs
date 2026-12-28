package tts

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
)

const maxTextLen = 300

var (
	macVoiceOnce sync.Once
	macVoiceName string
)

// SynthesizeWAV generates a WAV audio payload for the given text using the OS native TTS engine.
func SynthesizeWAV(ctx context.Context, text string) ([]byte, error) {
	clean := sanitizeText(text)
	if clean == "" {
		return nil, errors.New("empty text")
	}

	tmpDir, err := os.MkdirTemp("", "ytchat-tts-*")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(tmpDir)

	outPath := filepath.Join(tmpDir, "speech.wav")

	switch runtime.GOOS {
	case "darwin":
		if err := synthesizeMac(ctx, clean, outPath); err != nil {
			return nil, err
		}
	case "windows":
		if err := synthesizeWindows(ctx, clean, outPath); err != nil {
			return nil, err
		}
	default:
		return nil, fmt.Errorf("native tts unsupported on %s", runtime.GOOS)
	}

	return os.ReadFile(outPath)
}

func synthesizeMac(ctx context.Context, text, outPath string) error {
	voice := detectMacIndonesianVoice(ctx)
	args := []string{"-o", outPath, "--data-format=LEI16@22050"}
	if voice != "" {
		args = append(args, "-v", voice)
	}
	args = append(args, text)

	cmd := exec.CommandContext(ctx, "say", args...)
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("say failed: %w (%s)", err, strings.TrimSpace(string(out)))
	}
	return nil
}

func detectMacIndonesianVoice(ctx context.Context) string {
	macVoiceOnce.Do(func() {
		out, err := exec.CommandContext(ctx, "say", "-v", "?").Output()
		if err != nil {
			return
		}
		for _, line := range strings.Split(string(out), "\n") {
			if strings.Contains(line, "id_ID") {
				fields := strings.Fields(line)
				if len(fields) > 0 {
					macVoiceName = fields[0]
					return
				}
			}
		}
	})
	return macVoiceName
}

func synthesizeWindows(ctx context.Context, text, outPath string) error {
	script := `
Add-Type -AssemblyName System.Speech
$synth = New-Object System.Speech.Synthesis.SpeechSynthesizer
$synth.SetOutputToWaveFile($env:TTS_OUT)
$synth.Speak($env:TTS_TEXT)
$synth.Dispose()
`
	cmd := exec.CommandContext(ctx, "powershell", "-NoProfile", "-NonInteractive", "-Command", script)
	cmd.Env = append(os.Environ(), "TTS_TEXT="+text, "TTS_OUT="+outPath)
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("powershell tts failed: %w (%s)", err, strings.TrimSpace(string(out)))
	}
	return nil
}

func sanitizeText(s string) string {
	s = strings.Join(strings.Fields(s), " ")
	runes := []rune(s)
	if len(runes) > maxTextLen {
		s = string(runes[:maxTextLen])
	}
	return strings.TrimSpace(s)
}
