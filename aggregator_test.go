package main

import (
	"testing"
	"time"
)

func TestSemanticsFor(t *testing.T) {
	cases := []struct {
		provider, executor string
		want               tokenSemantics
	}{
		{"claude", "claudeexecutor", semanticsIndependent},
		{"anthropic", "", semanticsIndependent},
		{"openai", "", semanticsSubset},
		{"", "openaicompatexecutor", semanticsSubset},
		{"openai-compatibility", "", semanticsSubset},
		{"openai-compatible-foo", "", semanticsSubset},
		{"codex", "", semanticsSubset},
		{"kimi", "", semanticsSubset},
		{"openrouter", "", semanticsSubset},
		{"gemini", "", semanticsSeparateReasoning},
		{"aistudio", "", semanticsSeparateReasoning},
		{"vertex", "", semanticsSeparateReasoning},
		{"antigravity", "", semanticsSeparateReasoning},
		{"foo", "bar", semanticsUnknown},
		{"", "", semanticsUnknown},
		{"unknown", "unknown", semanticsUnknown},
	}
	for _, tc := range cases {
		if got := semanticsFor(tc.provider, tc.executor); got != tc.want {
			t.Errorf("semanticsFor(%q, %q) = %d, want %d", tc.provider, tc.executor, got, tc.want)
		}
	}
}

func newTestAggregator() *Aggregator {
	a := newAggregator()
	a.nowFunc = func() time.Time { return time.Date(2026, 10, 2, 12, 0, 0, 0, time.Local) }
	return a
}

func localTime(y int, m time.Month, d, hh int) time.Time {
	return time.Date(y, m, d, hh, 0, 0, 0, time.Local)
}

func statsOf(t *testing.T, a *Aggregator, day, model string) *ModelStats {
	t.Helper()
	a.mu.RLock()
	defer a.mu.RUnlock()
	dd := a.days[day]
	if dd == nil {
		t.Fatalf("no day %s", day)
	}
	ms := dd.Models[model]
	if ms == nil {
		t.Fatalf("no model %s on %s", model, day)
	}
	return ms
}

func TestAddOpenAISemantics(t *testing.T) {
	a := newTestAggregator()
	a.Add(UsageRecord{
		Provider: "openai", Model: "gpt-5", RequestedAt: localTime(2026, 10, 2, 10),
		Detail: UsageDetail{InputTokens: 100, CacheReadTokens: 40, OutputTokens: 50, ReasoningTokens: 10},
	})
	ms := statsOf(t, a, "2026-10-02", "gpt-5")
	if ms.Requests != 1 || ms.FailedRequests != 0 {
		t.Fatalf("requests = %+v", ms)
	}
	if ms.InputTokens != 100 { // subset: cache already inside input
		t.Fatalf("InputTokens = %d, want 100", ms.InputTokens)
	}
	if ms.CacheReadTokens != 40 || ms.OutputTokens != 50 || ms.ReasoningTokens != 10 {
		t.Fatalf("stats = %+v", ms)
	}
	if ms.TotalTokens != 150 {
		t.Fatalf("TotalTokens = %d, want 150", ms.TotalTokens)
	}
}

func TestAddClaudeSemantics(t *testing.T) {
	a := newTestAggregator()
	a.Add(UsageRecord{
		Provider: "claude", Model: "claude-opus-4-5", RequestedAt: localTime(2026, 10, 2, 10),
		Detail: UsageDetail{InputTokens: 100, CacheReadTokens: 40, CacheCreationTokens: 10, OutputTokens: 50},
	})
	ms := statsOf(t, a, "2026-10-02", "claude-opus-4-5")
	if ms.InputTokens != 150 { // independent: input + cache read + cache creation
		t.Fatalf("InputTokens = %d, want 150", ms.InputTokens)
	}
	if ms.TotalTokens != 200 {
		t.Fatalf("TotalTokens = %d, want 200", ms.TotalTokens)
	}
}

func TestAddGeminiSemantics(t *testing.T) {
	a := newTestAggregator()
	a.Add(UsageRecord{
		Provider: "gemini", Model: "gemini-3-pro", RequestedAt: localTime(2026, 10, 2, 10),
		Detail: UsageDetail{InputTokens: 100, CacheReadTokens: 40, OutputTokens: 50, ReasoningTokens: 20},
	})
	ms := statsOf(t, a, "2026-10-02", "gemini-3-pro")
	if ms.InputTokens != 100 {
		t.Fatalf("InputTokens = %d, want 100", ms.InputTokens)
	}
	if ms.OutputTokens != 70 { // separate reasoning: output + reasoning
		t.Fatalf("OutputTokens = %d, want 70", ms.OutputTokens)
	}
	if ms.TotalTokens != 170 {
		t.Fatalf("TotalTokens = %d, want 170", ms.TotalTokens)
	}
}

func TestAddAccumulatesAndCountsFailures(t *testing.T) {
	a := newTestAggregator()
	rec := UsageRecord{Provider: "openai", Model: "gpt-5", RequestedAt: localTime(2026, 10, 2, 10),
		Detail: UsageDetail{InputTokens: 100, OutputTokens: 50}}
	a.Add(rec)
	a.Add(rec)
	failed := rec
	failed.Failed = true
	a.Add(failed)
	ms := statsOf(t, a, "2026-10-02", "gpt-5")
	if ms.Requests != 3 || ms.FailedRequests != 1 {
		t.Fatalf("requests=%d failed=%d", ms.Requests, ms.FailedRequests)
	}
	if ms.InputTokens != 300 || ms.OutputTokens != 150 {
		t.Fatalf("stats = %+v", ms)
	}
}

func TestAddNegativeClampAndModelFallback(t *testing.T) {
	a := newTestAggregator()
	a.Add(UsageRecord{
		Provider: "openai", Model: "real-model", ResponseModel: "resp-model", Alias: "alias-model",
		RequestedAt: localTime(2026, 10, 2, 10),
		Detail:      UsageDetail{InputTokens: -5, CacheReadTokens: -1, OutputTokens: -2, ReasoningTokens: -3},
	})
	ms := statsOf(t, a, "2026-10-02", "alias-model")
	if ms.InputTokens != 0 || ms.OutputTokens != 0 || ms.TotalTokens != 0 {
		t.Fatalf("negative values not clamped: %+v", ms)
	}
	a.Add(UsageRecord{Provider: "openai", RequestedAt: localTime(2026, 10, 2, 10)})
	statsOf(t, a, "2026-10-02", "unknown")
}

func TestAliasModelKeyPriority(t *testing.T) {
	cases := []struct {
		name string
		rec  UsageRecord
		want string
	}{
		{
			name: "alias wins over model and response model",
			rec:  UsageRecord{Alias: "my-alias", Model: "real-model", ResponseModel: "resp-model"},
			want: "my-alias",
		},
		{
			name: "empty alias falls back to model over response model",
			rec:  UsageRecord{Alias: "  ", Model: "real-model", ResponseModel: "resp-model"},
			want: "real-model",
		},
		{
			name: "empty alias and model fall back to response model",
			rec:  UsageRecord{Alias: "", Model: "", ResponseModel: "resp-model"},
			want: "resp-model",
		},
		{
			name: "all empty returns unknown",
			rec:  UsageRecord{},
			want: "unknown",
		},
		{
			name: "values are trimmed",
			rec:  UsageRecord{Alias: "  my-alias  "},
			want: "my-alias",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := aliasModelKey(tc.rec); got != tc.want {
				t.Fatalf("aliasModelKey(%+v) = %q, want %q", tc.rec, got, tc.want)
			}
		})
	}
}

func TestModelFirstKey(t *testing.T) {
	cases := []struct {
		name string
		rec  UsageRecord
		want string
	}{
		{
			name: "model wins over alias and response model",
			rec:  UsageRecord{Alias: "my-alias", Model: "real-model", ResponseModel: "resp-model"},
			want: "real-model",
		},
		{
			name: "empty model falls back to response model over alias",
			rec:  UsageRecord{Alias: "my-alias", Model: " ", ResponseModel: "resp-model"},
			want: "resp-model",
		},
		{
			name: "empty model and response model fall back to alias",
			rec:  UsageRecord{Alias: "my-alias", Model: "", ResponseModel: ""},
			want: "my-alias",
		},
		{
			name: "all empty returns unknown",
			rec:  UsageRecord{},
			want: "unknown",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := modelFirstKey(tc.rec); got != tc.want {
				t.Fatalf("modelFirstKey(%+v) = %q, want %q", tc.rec, got, tc.want)
			}
		})
	}
}

func TestAddDualViews(t *testing.T) {
	a := newTestAggregator()
	rec := UsageRecord{
		Provider: "openai", Alias: "my-alias", Model: "real-model", ResponseModel: "resp-model",
		RequestedAt: localTime(2026, 10, 2, 10),
		Detail:      UsageDetail{InputTokens: 100, OutputTokens: 50},
	}
	a.Add(rec)
	a.Add(rec)

	days := a.Snapshot("2026-10-02", "2026-10-02")
	if len(days) != 1 {
		t.Fatalf("days = %+v", days)
	}
	day := days[0]
	if len(day.Models) != 1 || day.Models["my-alias"] == nil {
		t.Fatalf("Models should only contain my-alias: %+v", day.Models)
	}
	if got := day.Models["my-alias"]; got.Requests != 2 || got.InputTokens != 200 || got.OutputTokens != 100 || got.TotalTokens != 300 {
		t.Fatalf("Models[my-alias] = %+v", got)
	}
	if len(day.ModelsByModel) != 1 || day.ModelsByModel["real-model"] == nil {
		t.Fatalf("ModelsByModel should only contain real-model: %+v", day.ModelsByModel)
	}
	if got := day.ModelsByModel["real-model"]; got.Requests != 2 || got.InputTokens != 200 || got.OutputTokens != 100 || got.TotalTokens != 300 {
		t.Fatalf("ModelsByModel[real-model] = %+v", got)
	}

	// Snapshot must deep-copy ModelsByModel values.
	day.ModelsByModel["real-model"].Requests = 99
	if got := a.Snapshot("2026-10-02", "2026-10-02")[0].ModelsByModel["real-model"].Requests; got != 2 {
		t.Fatalf("Snapshot shared ModelsByModel pointers, requests mutated to %d", got)
	}
}

func TestEnsureModelsByModelOnce(t *testing.T) {
	a := newTestAggregator()
	a.days["2026-10-02"] = &DayData{
		Day:    "2026-10-02",
		Models: map[string]*ModelStats{"old-model": {Requests: 5, TotalTokens: 500}},
	}
	dayData := a.days["2026-10-02"]
	ensureModelsByModel(dayData)
	ensureModelsByModel(dayData)
	if dayData.ModelsByModel["old-model"] == dayData.Models["old-model"] {
		t.Fatal("ensureModelsByModel must deep copy ModelStats, not share pointers")
	}

	a.Add(UsageRecord{
		Provider: "openai", Model: "old-model", RequestedAt: localTime(2026, 10, 2, 11),
		Detail: UsageDetail{InputTokens: 100, OutputTokens: 50},
	})
	got := dayData.ModelsByModel["old-model"]
	if got.Requests != 6 || got.TotalTokens != 650 {
		t.Fatalf("ModelsByModel[old-model] = %+v, want Requests=6 TotalTokens=650 (no double backfill)", got)
	}
}

func TestAddZeroRequestedAtUsesNowFunc(t *testing.T) {
	a := newTestAggregator()
	a.Add(UsageRecord{Provider: "openai", Model: "gpt-5", Detail: UsageDetail{InputTokens: 1}})
	statsOf(t, a, "2026-10-02", "gpt-5")
}

func TestAddTpsDecodeTime(t *testing.T) {
	a := newTestAggregator()
	base := UsageRecord{
		Provider: "openai", Model: "gpt-5", RequestedAt: localTime(2026, 10, 2, 10),
		Detail: UsageDetail{InputTokens: 100, OutputTokens: 50},
	}

	// streaming: decode = latency - ttft = 3000ms - 500ms = 2500ms
	streaming := base
	streaming.Latency = 3 * time.Second
	streaming.TTFT = 500 * time.Millisecond
	a.Add(streaming)
	ms := statsOf(t, a, "2026-10-02", "gpt-5")
	if ms.DecodeMs != 2500 || ms.DecodeTokens != 50 {
		t.Fatalf("streaming decode = %dms/%dtok, want 2500ms/50tok", ms.DecodeMs, ms.DecodeTokens)
	}

	// non-streaming: ttft is zero, decode falls back to latency = 2000ms
	nonStreaming := base
	nonStreaming.Latency = 2 * time.Second
	a.Add(nonStreaming)
	if ms.DecodeMs != 4500 || ms.DecodeTokens != 100 {
		t.Fatalf("after non-streaming = %dms/%dtok, want 4500ms/100tok", ms.DecodeMs, ms.DecodeTokens)
	}

	// failed requests never contribute decode samples
	failed := base
	failed.Failed = true
	failed.Latency = 9 * time.Second
	a.Add(failed)
	if ms.DecodeMs != 4500 || ms.DecodeTokens != 100 {
		t.Fatalf("failed request leaked into decode: %dms/%dtok", ms.DecodeMs, ms.DecodeTokens)
	}

	// zero-output requests never contribute decode samples
	noOutput := base
	noOutput.Detail.OutputTokens = 0
	noOutput.Latency = 9 * time.Second
	a.Add(noOutput)
	if ms.DecodeMs != 4500 || ms.DecodeTokens != 100 {
		t.Fatalf("zero-output request leaked into decode: %dms/%dtok", ms.DecodeMs, ms.DecodeTokens)
	}

	// zero-latency requests contribute nothing either
	noTiming := base
	a.Add(noTiming)
	if ms.DecodeMs != 4500 || ms.DecodeTokens != 100 {
		t.Fatalf("zero-latency request leaked into decode: %dms/%dtok", ms.DecodeMs, ms.DecodeTokens)
	}
}

func TestAddTpsOddTimings(t *testing.T) {
	a := newTestAggregator()
	// ttft >= latency (degenerate): falls back to full latency
	a.Add(UsageRecord{
		Provider: "openai", Model: "gpt-5", RequestedAt: localTime(2026, 10, 2, 10),
		Latency: time.Second, TTFT: 1500 * time.Millisecond,
		Detail: UsageDetail{InputTokens: 10, OutputTokens: 10},
	})
	ms := statsOf(t, a, "2026-10-02", "gpt-5")
	if ms.DecodeMs != 1000 || ms.DecodeTokens != 10 {
		t.Fatalf("degenerate timing = %dms/%dtok, want 1000ms/10tok", ms.DecodeMs, ms.DecodeTokens)
	}
}

func TestSnapshotRangeSortAndDeepCopy(t *testing.T) {
	a := newTestAggregator()
	for _, day := range []string{"2026-10-02", "2026-10-01", "2026-09-30", "2026-10-05"} {
		parsed, errParse := time.ParseInLocation("2006-01-02", day, time.Local)
		if errParse != nil {
			t.Fatalf("parse %s: %v", day, errParse)
		}
		a.Add(UsageRecord{Provider: "openai", Model: "gpt-5", RequestedAt: parsed,
			Detail: UsageDetail{InputTokens: 1, OutputTokens: 1}})
	}
	days := a.Snapshot("2026-10-01", "2026-10-02")
	if len(days) != 2 || days[0].Day != "2026-10-01" || days[1].Day != "2026-10-02" {
		t.Fatalf("days = %+v", days)
	}
	// mutate the snapshot; the aggregate must not change
	days[0].Models["gpt-5"].Requests = 999
	if got := statsOf(t, a, "2026-10-01", "gpt-5").Requests; got != 1 {
		t.Fatalf("snapshot is not a deep copy, requests = %d", got)
	}
}

func TestAliasMappingLearnedAndPersisted(t *testing.T) {
	dir := t.TempDir()
	a := newTestAggregator()
	a.cfg = pluginConfig{DataDir: dir, RetentionDays: defaultRetentionDays}

	a.Add(UsageRecord{Provider: "openai", Alias: "b-alias", Model: "m1", RequestedAt: localTime(2026, 10, 2, 9)})
	a.Add(UsageRecord{Provider: "openai", Alias: "a-alias", Model: "m1", RequestedAt: localTime(2026, 10, 2, 10)})
	a.Add(UsageRecord{Provider: "openai", Model: "m2", RequestedAt: localTime(2026, 10, 2, 11)})
	a.flushDirty()

	b := newTestAggregator()
	b.cfg = pluginConfig{DataDir: dir, RetentionDays: defaultRetentionDays}
	b.loadFromDisk()

	aliasToModel, modelToAlias := b.mappingSnapshot()
	if len(aliasToModel) != 2 || aliasToModel["a-alias"] != "m1" || aliasToModel["b-alias"] != "m1" {
		t.Fatalf("loaded aliasToModel = %v", aliasToModel)
	}
	if modelToAlias["m1"] != "a-alias" {
		t.Fatalf("modelToAlias[m1] = %q, want lexicographically smallest a-alias", modelToAlias["m1"])
	}
	if _, exists := aliasToModel["m2"]; exists {
		t.Fatalf("record without alias should not create mapping: %v", aliasToModel)
	}
}

func TestRegroupBuckets(t *testing.T) {
	src := map[string]*ModelStats{
		"kimi-k3.2-flash":    {Requests: 5, InputTokens: 80, CacheReadTokens: 20, TotalTokens: 100, DecodeTokens: 20, DecodeMs: 1000},
		"of-kimi-k3.2-flash": {Requests: 3, InputTokens: 40, CacheReadTokens: 10, TotalTokens: 60, DecodeTokens: 20, DecodeMs: 500},
	}
	aliasToModel := map[string]string{"of-kimi-k3.2-flash": "kimi-k3.2-flash"}
	modelToAlias := map[string]string{"kimi-k3.2-flash": "of-kimi-k3.2-flash"}

	byModel := regroupBuckets(src, func(k string) string {
		if m := aliasToModel[k]; m != "" {
			return m
		}
		return k
	})
	if len(byModel) != 1 || byModel["kimi-k3.2-flash"] == nil {
		t.Fatalf("byModel keys = %+v", byModel)
	}
	if got := byModel["kimi-k3.2-flash"]; got.Requests != 8 || got.TotalTokens != 160 || got.CacheReadTokens != 30 || got.DecodeMs != 1500 {
		t.Fatalf("byModel merged stats = %+v", got)
	}
	// Source must not be mutated by regrouping.
	if src["kimi-k3.2-flash"].Requests != 5 {
		t.Fatal("regroupBuckets mutated input stats")
	}

	byAlias := regroupBuckets(src, func(k string) string {
		if al := modelToAlias[k]; al != "" {
			return al
		}
		return k
	})
	if len(byAlias) != 1 || byAlias["of-kimi-k3.2-flash"] == nil || byAlias["of-kimi-k3.2-flash"].Requests != 8 {
		t.Fatalf("byAlias = %+v", byAlias)
	}
}
