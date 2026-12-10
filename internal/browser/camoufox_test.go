package browser

import (
	"archive/zip"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestCamoufoxLaunchEnvDeterministicAndFiltered(t *testing.T) {
	tmp := t.TempDir()
	bundleDir := filepath.Join(tmp, "camoufox-bundle")
	if err := os.MkdirAll(filepath.Join(bundleDir, "fonts", "LMW"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(bundleDir, "fonts", "W"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(bundleDir, "fontconfig", "windows"), 0o755); err != nil {
		t.Fatal(err)
	}
	binPath := filepath.Join(bundleDir, "camoufox-bin")
	if err := os.WriteFile(binPath, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(bundleDir, "fontconfig", "windows", "fonts.conf"), []byte("<fontconfig>\n\t<dir prefix=\"cwd\">fonts</dir>\n</fontconfig>"), 0o644); err != nil {
		t.Fatal(err)
	}
	// Fake properties.json listing known keys (omitting webGl:renderer to verify filtering)
	props := []map[string]any{
		{"property": "navigator.userAgent"},
		{"property": "navigator.platform"},
		{"property": "navigator.oscpu"},
		{"property": "navigator.hardwareConcurrency"},
		{"property": "screen.width"},
		{"property": "screen.height"},
		{"property": "timezone"},
		{"property": "locale:language"},
		{"property": "locale:region"},
		{"property": "headers.Accept-Language"},
		{"property": "webrtc:ipv4"},
	}
	rawProps, _ := json.Marshal(props)
	if err := os.WriteFile(filepath.Join(bundleDir, "properties.json"), rawProps, 0o644); err != nil {
		t.Fatal(err)
	}
	groups := map[string]any{
		"readBy": map[string][]string{
			"win": {"LMW", "W"},
			"mac": {"M"},
		},
	}
	rawGroups, _ := json.Marshal(groups)
	if err := os.WriteFile(filepath.Join(bundleDir, "fonts", "groups.json"), rawGroups, 0o644); err != nil {
		t.Fatal(err)
	}

	fp := sessionFP{
		Timezone:   "America/Los_Angeles",
		Locale:     "en-US",
		AcceptLang: "en-US,en",
		WebRTCIP:   "203.0.113.42",
	}
	env1, prefs1, seed1, err := CamoufoxLaunchEnv(binPath, tmp, 123456, fp, 1280, 900, true)
	if err != nil {
		t.Fatal(err)
	}
	env2, _, seed2, err := CamoufoxLaunchEnv(binPath, tmp, 123456, fp, 1280, 900, true)
	if err != nil {
		t.Fatal(err)
	}

	if seed1 != 123456 || seed2 != 123456 {
		t.Fatalf("expected deterministic seed 123456, got %d / %d", seed1, seed2)
	}
	if env1["CAMOU_CONFIG_1"] == "" {
		t.Fatal("expected CAMOU_CONFIG_1 to be populated")
	}
	if env1["CAMOU_CONFIG_1"] != env2["CAMOU_CONFIG_1"] {
		t.Fatal("expected deterministic CAMOU_CONFIG across identical seeds")
	}

	var buf strings.Builder
	for i := 1; ; i++ {
		v, ok := env1[fmt.Sprintf("CAMOU_CONFIG_%d", i)]
		if !ok {
			break
		}
		buf.WriteString(v)
	}
	var cfg map[string]any
	if err := json.Unmarshal([]byte(buf.String()), &cfg); err != nil {
		t.Fatalf("invalid CAMOU_CONFIG json: %v", err)
	}
	if cfg["navigator.platform"] != "Win32" {
		t.Fatalf("expected Win32 platform, got %v", cfg["navigator.platform"])
	}
	if cfg["timezone"] != "America/Los_Angeles" || cfg["locale:language"] != "en" || cfg["locale:region"] != "US" {
		t.Fatalf("locale/timezone mismatch: %v", cfg)
	}
	if cfg["webrtc:ipv4"] != "203.0.113.42" {
		t.Fatalf("expected webrtc:ipv4=203.0.113.42, got %v", cfg["webrtc:ipv4"])
	}
	if _, leaked := cfg["webGl:renderer"]; leaked {
		t.Fatal("expected keys absent from properties.json to be filtered out")
	}
	if env1["FONTCONFIG_FILE"] == "" {
		t.Fatal("expected FONTCONFIG_FILE pointing to generated fonts.conf")
	}
	fcBytes, err := os.ReadFile(env1["FONTCONFIG_FILE"])
	if err != nil {
		t.Fatalf("read FONTCONFIG_FILE: %v", err)
	}
	fcText := string(fcBytes)
	if !strings.Contains(fcText, filepath.Join(bundleDir, "fonts", "W")) || strings.Contains(fcText, filepath.Join(bundleDir, "fonts", "M")) {
		t.Fatalf("unexpected fontconfig dirs: %s", fcText)
	}
	if prefs1["dom.webdriver.enabled"] != false || prefs1["network.proxy.socks_remote_dns"] != true {
		t.Fatalf("expected firefox user prefs populated, got %v", prefs1)
	}
}

func TestSafeExtractZipRejectsZipSlip(t *testing.T) {
	tmp := t.TempDir()
	zipPath := filepath.Join(tmp, "evil.zip")
	f, err := os.Create(zipPath)
	if err != nil {
		t.Fatal(err)
	}
	zw := zip.NewWriter(f)
	w, err := zw.Create("../escape.txt")
	if err != nil {
		t.Fatal(err)
	}
	_, _ = w.Write([]byte("pwn"))
	_ = zw.Close()
	_ = f.Close()

	if err := safeExtractZip(zipPath, filepath.Join(tmp, "out")); err == nil {
		t.Fatal("expected ZipSlip archive to be rejected")
	}
}
