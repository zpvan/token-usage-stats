package main

import (
	"sort"
	"strings"
	"sync"
	"time"
)

// tokenSemantics classifies how a provider partitions token counters,
// mirroring tokenAccountingSemanticsFor in CPA sdk/cliproxy/usage/accounting.go.
type tokenSemantics int

const (
	semanticsUnknown tokenSemantics = iota
	semanticsSubset
	semanticsIndependent
	semanticsSeparateReasoning
)

// semanticsFor maps provider/executor identifiers to token accounting semantics.
func semanticsFor(provider, executorType string) tokenSemantics {
	normalizedProvider := strings.ToLower(strings.TrimSpace(provider))
	normalizedExecutor := strings.ToLower(strings.TrimSpace(executorType))
	value := strings.TrimSpace(normalizedProvider + " " + normalizedExecutor)
	if value == "" || value == "unknown" || value == "unknown unknown" {
		return semanticsUnknown
	}
	if normalizedExecutor == "openaicompatexecutor" || normalizedProvider == "openai-compatibility" || strings.HasPrefix(normalizedProvider, "openai-compatible-") {
		return semanticsSubset
	}
	if strings.Contains(value, "claude") || strings.Contains(value, "anthropic") {
		return semanticsIndependent
	}
	for _, marker := range []string{"gemini", "aistudio", "antigravity", "vertex", "interaction"} {
		if strings.Contains(value, marker) {
			return semanticsSeparateReasoning
		}
	}
	for _, marker := range []string{"openai", "codex", "xai", "grok", "kimi", "qwen", "deepseek", "openrouter"} {
		if strings.Contains(value, marker) {
			return semanticsSubset
		}
	}
	return semanticsUnknown
}

// UsageDetail mirrors the token counters of pluginapi.UsageDetail.
type UsageDetail struct {
	InputTokens         int64
	OutputTokens        int64
	ReasoningTokens     int64
	CachedTokens        int64
	CacheReadTokens     int64
	CacheCreationTokens int64
	TotalTokens         int64
}

// UsageRecord mirrors the fields of pluginapi.UsageRecord consumed by this plugin.
type UsageRecord struct {
	Provider      string
	ExecutorType  string
	Model         string
	Alias         string
	ResponseModel string
	RequestedAt   time.Time
	Latency       time.Duration
	TTFT          time.Duration
	Failed        bool
	Detail        UsageDetail
}

// ModelStats holds accumulated counters for one model on one day.
type ModelStats struct {
	Requests            int64 `json:"requests"`
	FailedRequests      int64 `json:"failed_requests"`
	InputTokens         int64 `json:"input_tokens"`
	CacheReadTokens     int64 `json:"cache_read_tokens"`
	CacheCreationTokens int64 `json:"cache_creation_tokens"`
	OutputTokens        int64 `json:"output_tokens"`
	ReasoningTokens     int64 `json:"reasoning_tokens"`
	TotalTokens         int64 `json:"total_tokens"`
	// DecodeTokens and DecodeMs feed the TPS (tokens per second) figure:
	// TPS = DecodeTokens / (DecodeMs/1000). Only successful requests with
	// output contribute samples.
	DecodeTokens int64 `json:"decode_tokens"`
	DecodeMs     int64 `json:"decode_ms"`
}

// DayData is the per-day aggregate document persisted to disk.
type DayData struct {
	Day           string                 `json:"day"`
	Models        map[string]*ModelStats `json:"models"`
	ModelsByModel map[string]*ModelStats `json:"models_by_model,omitempty"`
}

func dayOf(t time.Time, nowFunc func() time.Time) string {
	if t.IsZero() {
		t = nowFunc()
	}
	return t.Local().Format("2006-01-02")
}

func firstNonEmpty(values ...string) string {
	for _, value := range values {
		if trimmed := strings.TrimSpace(value); trimmed != "" {
			return trimmed
		}
	}
	return ""
}

// aliasModelKey picks the alias-first bucket name: alias, then model,
// then the model reported in the response, and "unknown" as a last resort.
func aliasModelKey(rec UsageRecord) string {
	model := firstNonEmpty(rec.Alias, rec.Model, rec.ResponseModel)
	if model == "" {
		return "unknown"
	}
	return model
}

// modelFirstKey picks the model-first bucket name: model, then the model
// reported in the response, then alias, and "unknown" as a last resort.
func modelFirstKey(rec UsageRecord) string {
	model := firstNonEmpty(rec.Model, rec.ResponseModel, rec.Alias)
	if model == "" {
		return "unknown"
	}
	return model
}

func nonNegative(value int64) int64 {
	if value < 0 {
		return 0
	}
	return value
}

func copyModelMap(src map[string]*ModelStats) map[string]*ModelStats {
	if src == nil {
		return nil
	}
	out := make(map[string]*ModelStats, len(src))
	for key, stats := range src {
		copied := *stats
		out[key] = &copied
	}
	return out
}

// ensureModelsByModel backfills ModelsByModel from Models for day aggregates
// written before the model-first view existed. It only runs when ModelsByModel
// is nil, so existing buckets are never double counted or overwritten.
func ensureModelsByModel(dd *DayData) {
	if dd.ModelsByModel == nil {
		dd.ModelsByModel = copyModelMap(dd.Models)
		if dd.ModelsByModel == nil {
			dd.ModelsByModel = make(map[string]*ModelStats)
		}
	}
}

func mergeInto(m map[string]*ModelStats, key string, delta *ModelStats) {
	stats := m[key]
	if stats == nil {
		stats = &ModelStats{}
		m[key] = stats
	}
	stats.Requests += delta.Requests
	stats.FailedRequests += delta.FailedRequests
	stats.InputTokens += delta.InputTokens
	stats.CacheReadTokens += delta.CacheReadTokens
	stats.CacheCreationTokens += delta.CacheCreationTokens
	stats.OutputTokens += delta.OutputTokens
	stats.ReasoningTokens += delta.ReasoningTokens
	stats.TotalTokens += delta.TotalTokens
	stats.DecodeTokens += delta.DecodeTokens
	stats.DecodeMs += delta.DecodeMs
}

func copyDayData(dd *DayData) DayData {
	return DayData{
		Day:           dd.Day,
		Models:        copyModelMap(dd.Models),
		ModelsByModel: copyModelMap(dd.ModelsByModel),
	}
}

// agg is the process-wide aggregator instance (plugins run in-process).
var agg = newAggregator()

// Aggregator accumulates usage records in memory and flushes daily
// aggregates to disk. versions/flushed implement dirty tracking:
// a day is dirty when versions[day] > flushed[day].
type Aggregator struct {
	mu            sync.RWMutex
	days          map[string]*DayData
	versions      map[string]int64
	flushed       map[string]int64
	aliasToModel  map[string]string
	modelToAlias  map[string]string
	aliasMapVer   int64
	aliasMapFlush int64
	cfg           pluginConfig
	nowFunc       func() time.Time

	flushMu     sync.Mutex
	stopFlush   chan struct{}
	flushDone   chan struct{}
	flushActive bool
}

func newAggregator() *Aggregator {
	return &Aggregator{
		days:         make(map[string]*DayData),
		versions:     make(map[string]int64),
		flushed:      make(map[string]int64),
		aliasToModel: make(map[string]string),
		modelToAlias: make(map[string]string),
		cfg:          defaultConfig(),
		nowFunc:      time.Now,
	}
}

// Add folds one usage record into both grouping views of the in-memory aggregate.
func (a *Aggregator) Add(rec UsageRecord) {
	day := dayOf(rec.RequestedAt, a.nowFunc)
	semantics := semanticsFor(rec.Provider, rec.ExecutorType)

	cacheRead := nonNegative(rec.Detail.CacheReadTokens)
	cacheCreate := nonNegative(rec.Detail.CacheCreationTokens)
	reasoning := nonNegative(rec.Detail.ReasoningTokens)
	output := nonNegative(rec.Detail.OutputTokens)
	input := nonNegative(rec.Detail.InputTokens)

	totalInput := input
	if semantics == semanticsIndependent {
		totalInput = input + cacheRead + cacheCreate
	}
	totalOutput := output
	if semantics == semanticsSeparateReasoning {
		totalOutput = output + reasoning
	}

	delta := ModelStats{
		Requests:            1,
		InputTokens:         totalInput,
		CacheReadTokens:     cacheRead,
		CacheCreationTokens: cacheCreate,
		OutputTokens:        totalOutput,
		ReasoningTokens:     reasoning,
		TotalTokens:         totalInput + totalOutput,
	}
	if rec.Failed {
		delta.FailedRequests = 1
	}
	if decodeMs := decodeMillis(rec); decodeMs > 0 && totalOutput > 0 {
		delta.DecodeTokens = totalOutput
		delta.DecodeMs = decodeMs
	}

	a.mu.Lock()
	defer a.mu.Unlock()
	dayData := a.days[day]
	if dayData == nil {
		dayData = &DayData{
			Day:           day,
			Models:        make(map[string]*ModelStats),
			ModelsByModel: make(map[string]*ModelStats),
		}
		a.days[day] = dayData
	}
	ensureModelsByModel(dayData)
	mergeInto(dayData.Models, aliasModelKey(rec), &delta)
	mergeInto(dayData.ModelsByModel, modelFirstKey(rec), &delta)
	a.versions[day]++
	a.learnAliasLocked(rec)
}

// learnAliasLocked records the alias -> model relation from one record.
// a.mu must be held for writing.
func (a *Aggregator) learnAliasLocked(rec UsageRecord) {
	alias := firstNonEmpty(rec.Alias)
	model := firstNonEmpty(rec.Model, rec.ResponseModel)
	if alias == "" || model == "" || alias == model {
		return
	}
	if a.aliasToModel == nil {
		a.aliasToModel = make(map[string]string)
	}
	if prev, ok := a.aliasToModel[alias]; ok && prev == model {
		return
	}
	a.aliasToModel[alias] = model
	a.rebuildModelToAliasLocked()
	a.aliasMapVer++
}

// rebuildModelToAliasLocked derives the model -> alias map deterministically:
// aliases are visited in ascending lexical order so each model maps to its
// lexicographically smallest alias. a.mu must be held for writing.
func (a *Aggregator) rebuildModelToAliasLocked() {
	m2a := make(map[string]string, len(a.aliasToModel))
	aliases := make([]string, 0, len(a.aliasToModel))
	for alias := range a.aliasToModel {
		aliases = append(aliases, alias)
	}
	sort.Strings(aliases)
	for _, alias := range aliases {
		model := a.aliasToModel[alias]
		if _, exists := m2a[model]; !exists {
			m2a[model] = alias
		}
	}
	a.modelToAlias = m2a
}

// mappingSnapshot returns copies of the alias -> model and model -> alias maps.
func (a *Aggregator) mappingSnapshot() (map[string]string, map[string]string) {
	a.mu.RLock()
	defer a.mu.RUnlock()
	a2m := make(map[string]string, len(a.aliasToModel))
	for k, v := range a.aliasToModel {
		a2m[k] = v
	}
	m2a := make(map[string]string, len(a.modelToAlias))
	for k, v := range a.modelToAlias {
		m2a[k] = v
	}
	return a2m, m2a
}

// regroupBuckets projects src into buckets keyed by keyFn(k), summing counters
// of colliding keys. Input buckets and their ModelStats values are not mutated.
func regroupBuckets(src map[string]*ModelStats, keyFn func(string) string) map[string]*ModelStats {
	out := make(map[string]*ModelStats, len(src))
	for k, stats := range src {
		if stats == nil {
			continue
		}
		mergeInto(out, keyFn(k), stats)
	}
	return out
}

// decodeMillis returns the generation (decode) time of one request in
// milliseconds: latency minus TTFT for streaming requests, full latency when
// TTFT is unavailable or degenerate. Failed or untimed requests yield 0.
func decodeMillis(rec UsageRecord) int64 {
	if rec.Failed || rec.Latency <= 0 {
		return 0
	}
	latMs := rec.Latency.Milliseconds()
	ttftMs := rec.TTFT.Milliseconds()
	if ttftMs > 0 && latMs > ttftMs {
		return latMs - ttftMs
	}
	return latMs
}

// Snapshot returns deep copies of the aggregated days within [from, to]
// (inclusive, YYYY-MM-DD), sorted ascending by day.
func (a *Aggregator) Snapshot(from, to string) []DayData {
	a.mu.RLock()
	defer a.mu.RUnlock()
	days := make([]string, 0, len(a.days))
	for day := range a.days {
		if day >= from && day <= to {
			days = append(days, day)
		}
	}
	sort.Strings(days)
	out := make([]DayData, 0, len(days))
	for _, day := range days {
		out = append(out, copyDayData(a.days[day]))
	}
	return out
}

const flushInterval = 30 * time.Second

// configure applies a new plugin configuration: it loads retained days from
// the data directory (days already in memory win), prunes expired data from
// disk and memory, and starts the background flusher. In-memory data is
// preserved across reconfiguration.
func (a *Aggregator) configure(cfg pluginConfig) {
	a.mu.Lock()
	a.cfg = cfg
	a.mu.Unlock()

	a.loadFromDisk()
	a.cleanupExpired()
	a.startFlusher()
}

func (a *Aggregator) minRetentionDay() string {
	a.mu.RLock()
	cfg := a.cfg
	a.mu.RUnlock()
	return MinRetentionDay(a.nowFunc(), cfg.RetentionDays)
}

func (a *Aggregator) loadFromDisk() {
	a.mu.RLock()
	cfg := a.cfg
	a.mu.RUnlock()

	if diskMap, errAlias := LoadAliasMap(cfg.DataDir); errAlias == nil {
		a.mergeAliasMapFromDisk(diskMap)
	} else {
		stderrLog.Printf("failed to load alias map from %s: %v", cfg.DataDir, errAlias)
	}

	loaded, errLoad := LoadDays(cfg.DataDir, a.minRetentionDay())
	if errLoad != nil {
		stderrLog.Printf("failed to load aggregates from %s: %v", cfg.DataDir, errLoad)
		return
	}
	a.mergeDaysFromDisk(loaded)
}

func (a *Aggregator) mergeAliasMapFromDisk(diskMap map[string]string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.aliasToModel == nil {
		a.aliasToModel = make(map[string]string)
	}
	for alias, model := range diskMap {
		if alias != "" && model != "" && alias != model {
			a.aliasToModel[alias] = model
		}
	}
	a.rebuildModelToAliasLocked()
	a.aliasMapFlush = a.aliasMapVer
}

func (a *Aggregator) mergeDaysFromDisk(loaded map[string]*DayData) {
	a.mu.Lock()
	defer a.mu.Unlock()
	for day, data := range loaded {
		if _, exists := a.days[day]; !exists {
			a.days[day] = data
		}
	}
}
func (a *Aggregator) cleanupExpired() {
	minDay := a.minRetentionDay()
	a.mu.RLock()
	cfg := a.cfg
	a.mu.RUnlock()
	removed, errCleanup := CleanupDays(cfg.DataDir, minDay)
	if errCleanup != nil {
		stderrLog.Printf("failed to clean up expired aggregates in %s: %v", cfg.DataDir, errCleanup)
	} else if len(removed) > 0 {
		stderrLog.Printf("removed %d expired aggregate file(s) older than %s", len(removed), minDay)
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	for day := range a.days {
		if day < minDay {
			delete(a.days, day)
			delete(a.versions, day)
			delete(a.flushed, day)
		}
	}
}

// flushDirty atomically writes every day with unflushed changes, then marks
// the flushed version. Writes that arrive during a flush bump the version and
// are picked up by the next flush.
func (a *Aggregator) flushDirty() {
	type daySnapshot struct {
		data    DayData
		version int64
	}
	a.mu.RLock()
	cfg := a.cfg
	snapshots := make([]daySnapshot, 0)
	for day, data := range a.days {
		if a.versions[day] > a.flushed[day] {
			snapshots = append(snapshots, daySnapshot{data: copyDayData(data), version: a.versions[day]})
		}
	}
	aliasVersion := a.aliasMapVer
	var aliasSnapshot map[string]string
	if aliasVersion > a.aliasMapFlush {
		aliasSnapshot = make(map[string]string, len(a.aliasToModel))
		for k, v := range a.aliasToModel {
			aliasSnapshot[k] = v
		}
	}
	a.mu.RUnlock()

	for _, snapshot := range snapshots {
		if errSave := SaveDay(cfg.DataDir, snapshot.data); errSave != nil {
			stderrLog.Printf("failed to flush aggregate for %s: %v", snapshot.data.Day, errSave)
			continue
		}
		a.mu.Lock()
		if snapshot.version > a.flushed[snapshot.data.Day] {
			a.flushed[snapshot.data.Day] = snapshot.version
		}
		a.mu.Unlock()
	}

	if aliasSnapshot != nil {
		if errSave := SaveAliasMap(cfg.DataDir, aliasSnapshot); errSave != nil {
			stderrLog.Printf("failed to flush alias map for %s: %v", cfg.DataDir, errSave)
		} else {
			a.mu.Lock()
			if aliasVersion > a.aliasMapFlush {
				a.aliasMapFlush = aliasVersion
			}
			a.mu.Unlock()
		}
	}
}

// startFlusher launches the periodic flush goroutine exactly once.
func (a *Aggregator) startFlusher() {
	a.flushMu.Lock()
	defer a.flushMu.Unlock()
	if a.flushActive {
		return
	}
	stopFlush := make(chan struct{})
	flushDone := make(chan struct{})
	a.stopFlush = stopFlush
	a.flushDone = flushDone
	a.flushActive = true
	go func() {
		defer close(flushDone) // local capture: Shutdown may clear the fields
		ticker := time.NewTicker(flushInterval)
		defer ticker.Stop()
		for {
			select {
			case <-ticker.C:
				a.flushDirty()
				a.cleanupExpired()
			case <-stopFlush:
				return
			}
		}
	}()
}

// Shutdown stops the background flusher and performs a final flush. It is
// safe to call multiple times and on a never-configured aggregator.
func (a *Aggregator) Shutdown() {
	a.flushMu.Lock()
	if a.flushActive {
		close(a.stopFlush)
		a.flushActive = false
	}
	done := a.flushDone
	a.flushDone = nil
	a.flushMu.Unlock()
	if done != nil {
		<-done
	}
	a.flushDirty()
}
