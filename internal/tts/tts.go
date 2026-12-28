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

const (
	maxTextLen   = 300
	maxCacheSize = 64
)

var (
	macVoiceOnce sync.Once
	macVoiceName string

	cacheMu    sync.Mutex
	wavCache   = make(map[string][]byte)
	cacheOrder []string
)

// SynthesizeWAV generates a WAV audio payload for the given text using the OS native TTS engine.
func SynthesizeWAV(ctx context.Context, text string) ([]byte, error) {
	clean := sanitizeText(text)
	if clean == "" {
		return nil, errors.New("empty text")
	}

	if cached := getCachedWAV(clean); cached != nil {
		return cached, nil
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

	data, err := os.ReadFile(outPath)
	if err != nil {
		return nil, err
	}
	putCachedWAV(clean, data)
	return data, nil
}

func getCachedWAV(key string) []byte {
	cacheMu.Lock()
	defer cacheMu.Unlock()
	return wavCache[key]
}

func putCachedWAV(key string, data []byte) {
	cacheMu.Lock()
	defer cacheMu.Unlock()
	if _, exists := wavCache[key]; exists {
		return
	}
	wavCache[key] = data
	cacheOrder = append(cacheOrder, key)
	if len(cacheOrder) > maxCacheSize {
		oldest := cacheOrder[0]
		cacheOrder = cacheOrder[1:]
		delete(wavCache, oldest)
	}
}

func synthesizeMac(ctx context.Context, text, outPath string) error {
	voice := detectMacIndonesianVoice(ctx)
	args := []string{"-o", outPath, "--data-format=LEI16@22050", "-r", "195"}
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
$synth.Rate = 1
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
