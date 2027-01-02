package main

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestMinRetentionDay(t *testing.T) {
	now := time.Date(2026, 10, 2, 12, 0, 0, 0, time.Local)
	if got := MinRetentionDay(now, 30); got != "2026-09-03" {
		t.Fatalf("MinRetentionDay(30) = %s, want 2026-09-03", got)
	}
	if got := MinRetentionDay(now, 1); got != "2026-10-02" {
		t.Fatalf("MinRetentionDay(1) = %s, want 2026-10-02", got)
	}
	if got := MinRetentionDay(now, 0); got != "2026-10-02" {
		t.Fatalf("MinRetentionDay(0) = %s, want 2026-10-02 (clamped)", got)
	}
}

func sampleDay(day string) DayData {
	return DayData{Day: day, Models: map[string]*ModelStats{
		"gpt-5": {Requests: 2, InputTokens: 100, CacheReadTokens: 40, OutputTokens: 50, TotalTokens: 150},
	}}
}

func TestSaveAndLoadRoundTrip(t *testing.T) {
	dir := t.TempDir()
	if err := SaveDay(dir, sampleDay("2026-10-02")); err != nil {
		t.Fatalf("SaveDay: %v", err)
	}
	if _, errStat := os.Stat(filepath.Join(dir, "2026-10-02.json.tmp")); !os.IsNotExist(errStat) {
		t.Fatal("temp file left behind after atomic write")
	}
	loaded, err := LoadDays(dir, "2026-09-03")
	if err != nil {
		t.Fatalf("LoadDays: %v", err)
	}
	dd := loaded["2026-10-02"]
	if dd == nil {
		t.Fatal("day not loaded")
	}
	ms := dd.Models["gpt-5"]
	if ms == nil || ms.Requests != 2 || ms.InputTokens != 100 || ms.CacheReadTokens != 40 {
		t.Fatalf("loaded stats = %+v", ms)
	}
}

func TestSaveDayRejectsInvalidDay(t *testing.T) {
	dir := t.TempDir()
	if err := SaveDay(dir, sampleDay("2026-13-01")); err == nil {
		t.Fatal("expected error for invalid calendar day")
	}
	if err := SaveDay(dir, sampleDay("../evil")); err == nil {
		t.Fatal("expected error for path traversal day")
	}
}

func TestLoadDaysFiltersAndSkips(t *testing.T) {
	dir := t.TempDir()
	if err := SaveDay(dir, sampleDay("2026-10-02")); err != nil {
		t.Fatalf("SaveDay: %v", err)
	}
	if err := SaveDay(dir, sampleDay("2026-09-01")); err != nil {
		t.Fatalf("SaveDay: %v", err)
	}
	// corrupt file within retention: skipped, not fatal
	if errWrite := os.WriteFile(filepath.Join(dir, "2026-10-01.json"), []byte("{corrupt"), 0o644); errWrite != nil {
		t.Fatalf("write corrupt: %v", errWrite)
	}
	// non-matching files ignored
	if errWrite := os.WriteFile(filepath.Join(dir, "notes.txt"), []byte("hi"), 0o644); errWrite != nil {
		t.Fatalf("write notes: %v", errWrite)
	}
	if errWrite := os.WriteFile(filepath.Join(dir, "2026-10-03.json.tmp"), []byte("{}"), 0o644); errWrite != nil {
		t.Fatalf("write tmp: %v", errWrite)
	}
	loaded, err := LoadDays(dir, "2026-09-03")
	if err != nil {
		t.Fatalf("LoadDays: %v", err)
	}
	if len(loaded) != 1 || loaded["2026-10-02"] == nil {
		t.Fatalf("loaded = %v", loaded)
	}
}

func TestLoadDaysMissingDir(t *testing.T) {
	loaded, err := LoadDays(filepath.Join(t.TempDir(), "missing"), "2026-09-03")
	if err != nil {
		t.Fatalf("LoadDays on missing dir: %v", err)
	}
	if len(loaded) != 0 {
		t.Fatalf("loaded = %v, want empty", loaded)
	}
}

func TestCleanupDays(t *testing.T) {
	dir := t.TempDir()
	for _, day := range []string{"2026-09-01", "2026-09-02", "2026-10-01", "2026-10-02"} {
		if err := SaveDay(dir, sampleDay(day)); err != nil {
			t.Fatalf("SaveDay %s: %v", day, err)
		}
	}
	removed, err := CleanupDays(dir, "2026-10-01")
	if err != nil {
		t.Fatalf("CleanupDays: %v", err)
	}
	if len(removed) != 2 || removed[0] != "2026-09-01" || removed[1] != "2026-09-02" {
		t.Fatalf("removed = %v", removed)
	}
	for _, kept := range []string{"2026-10-01.json", "2026-10-02.json"} {
		if _, errStat := os.Stat(filepath.Join(dir, kept)); errStat != nil {
			t.Fatalf("kept file %s missing: %v", kept, errStat)
		}
	}
}

func TestCleanupDaysMissingDir(t *testing.T) {
	removed, err := CleanupDays(filepath.Join(t.TempDir(), "missing"), "2026-10-01")
	if err != nil || removed != nil {
		t.Fatalf("CleanupDays on missing dir = %v, %v", removed, err)
	}
}

func TestLoadDaysBackfillsModelsByModel(t *testing.T) {
	dir := t.TempDir()
	legacy := `{
  "day": "2026-10-02",
  "models": {
    "alias-x": { "requests": 3, "input_tokens": 300, "output_tokens": 60, "total_tokens": 360 }
  }
}
`
	if err := os.WriteFile(filepath.Join(dir, "2026-10-02.json"), []byte(legacy), 0o644); err != nil {
		t.Fatalf("write legacy file: %v", err)
	}
	loaded, err := LoadDays(dir, "2026-09-03")
	if err != nil {
		t.Fatalf("LoadDays: %v", err)
	}
	dd := loaded["2026-10-02"]
	if dd == nil {
		t.Fatal("day not loaded")
	}
	got := dd.ModelsByModel["alias-x"]
	if got == nil || got.Requests != 3 || got.TotalTokens != 360 {
		t.Fatalf("ModelsByModel not backfilled: %+v", dd.ModelsByModel)
	}
	if got == dd.Models["alias-x"] {
		t.Fatal("ModelsByModel entry shares pointer with Models entry")
	}
}

func TestSaveAndLoadRoundTripDualViews(t *testing.T) {
	dir := t.TempDir()
	data := DayData{
		Day: "2026-10-02",
		Models: map[string]*ModelStats{
			"alias-a": {Requests: 2, TotalTokens: 300},
		},
		ModelsByModel: map[string]*ModelStats{
			"model-1": {Requests: 1, TotalTokens: 100},
			"model-2": {Requests: 1, TotalTokens: 200},
		},
	}
	if err := SaveDay(dir, data); err != nil {
		t.Fatalf("SaveDay: %v", err)
	}
	loaded, err := LoadDays(dir, "2026-09-03")
	if err != nil {
		t.Fatalf("LoadDays: %v", err)
	}
	dd := loaded["2026-10-02"]
	if dd == nil {
		t.Fatal("day not loaded")
	}
	if len(dd.Models) != 1 || dd.Models["alias-a"] == nil || dd.Models["alias-a"].TotalTokens != 300 {
		t.Fatalf("Models = %+v", dd.Models)
	}
	if len(dd.ModelsByModel) != 2 || dd.ModelsByModel["model-1"] == nil || dd.ModelsByModel["model-2"].TotalTokens != 200 {
		t.Fatalf("ModelsByModel = %+v", dd.ModelsByModel)
	}
}

func TestAliasMapSaveLoadRoundTrip(t *testing.T) {
	dir := t.TempDir()

	missing, errMissing := LoadAliasMap(dir)
	if errMissing != nil || missing == nil || len(missing) != 0 {
		t.Fatalf("LoadAliasMap on missing file = %v, %v; want non-nil empty map", missing, errMissing)
	}

	want := map[string]string{"of-kimi-k3.2-flash": "kimi-k3.2-flash", "of-minimax-m3": "MiniMax-M3"}
	if err := SaveAliasMap(dir, want); err != nil {
		t.Fatalf("SaveAliasMap: %v", err)
	}
	if _, errStat := os.Stat(filepath.Join(dir, "alias-map.json.tmp")); !os.IsNotExist(errStat) {
		t.Fatal("temp file left behind after SaveAliasMap")
	}
	got, errLoad := LoadAliasMap(dir)
	if errLoad != nil {
		t.Fatalf("LoadAliasMap: %v", errLoad)
	}
	if len(got) != len(want) || got["of-kimi-k3.2-flash"] != "kimi-k3.2-flash" || got["of-minimax-m3"] != "MiniMax-M3" {
		t.Fatalf("LoadAliasMap = %v, want %v", got, want)
	}

	// alias-map.json must not be treated as a day file or pruned by retention.
	if err := os.WriteFile(filepath.Join(dir, "2026-01-01.json"), []byte(`{"day":"2026-01-01","models":{}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, errClean := CleanupDays(dir, "2026-10-01"); errClean != nil {
		t.Fatalf("CleanupDays: %v", errClean)
	}
	if _, errStat := os.Stat(filepath.Join(dir, "alias-map.json")); errStat != nil {
		t.Fatalf("alias-map.json was removed by CleanupDays: %v", errStat)
	}
}
