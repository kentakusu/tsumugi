package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// daemon.log の「[low memory]」の退役だけを、ID の頭 8 桁ごとに最後の時刻で拾う。
// 行は 2026-12-04〜05 の Windows の daemon.log（2.1.336）から写した形。
func TestParseLowMemRetired(t *testing.T) {
	dir := t.TempDir()
	log := "[2026-12-03T20:20:39.869Z] [bg] bg retire e4697b9c: settled, idle 40m [low memory]\n" +
		"[2026-12-03T20:35:42.726Z] [bg] bg: low memory (909MB free) — retiring settled workers before spawning e4697b9c\n" +
		"[2026-12-03T20:41:15.396Z] [bg] bg retire e4697b9c: settled, idle 6m [low memory]\n" +
		"[2026-12-03T20:41:15.389Z] [bg] bg retire 34ea2524: idle-prompt, idle 5m [low memory]\n" +
		"[2026-12-04T19:26:29.628Z] [bg] bg: post-takeover prewarm burst — respawned 0/2 stale workers, stopped on low memory (2 left) in 0s\n" +
		"[2026-11-29T10:00:00.000Z] [bg] bg retire 86d57c7b: settled, idle 8h\n" + // 8 時間の待機での退役（メモリではない）
		"[2026-12-03T20:41:16.000Z] [bg] bg settled 86d57c7b (done)\n"
	p := filepath.Join(dir, "daemon.log")
	os.WriteFile(p, []byte(log), 0o600)
	f, _ := os.Open(p)
	defer f.Close()
	got := parseLowMemRetired(f)
	if len(got) != 2 {
		t.Fatalf("[low memory] の退役は 2 本（e4697b9c・34ea2524）のはず: %v", got)
	}
	if want := time.Date(2026, 12, 3, 20, 41, 15, 396000000, time.UTC); !got["e4697b9c"].Equal(want) {
		t.Fatalf("最後の退役の時刻でない: %v", got["e4697b9c"])
	}
	if _, ok := got["86d57c7b"]; ok {
		t.Fatal("メモリでない退役（idle 8h）を拾った")
	}
}

// 片付けから lowMemHold の間は「起こし直す」を外し、外したと書く。過ぎたもの・メモリでないもの・
// 起こし直す以外（起こす・止める）は今までどおり（対照）。
func TestHoldLowMemory(t *testing.T) {
	now := time.Date(2026, 12, 5, 9, 0, 0, 0, time.UTC)
	old := lowMemRetired
	t.Cleanup(func() { lowMemRetired = old })
	lowMemRetired = func() map[string]time.Time {
		return map[string]time.Time{
			"aaaaaaaa": now.Add(-10 * time.Minute), // 控える
			"bbbbbbbb": now.Add(-40 * time.Minute), // 過ぎた
		}
	}
	states := map[string]affState{"x": {Sessions: map[string]sessionState{
		"recent": {SessionID: "aaaaaaaa-1111"},
		"past":   {SessionID: "bbbbbbbb-2222"},
		"other":  {SessionID: "cccccccc-3333"},
		"new":    {},
	}}}
	acts := []action{
		{Affiliation: "x", Name: "recent", Verb: "起こし直す"},
		{Affiliation: "x", Name: "past", Verb: "起こし直す"},
		{Affiliation: "x", Name: "other", Verb: "起こし直す"},
		{Affiliation: "x", Name: "new", Verb: "起こす"},
		{Affiliation: "x", Name: "recent", Verb: "止める"},
	}
	var out bytes.Buffer
	got, held := holdLowMemory(&out, acts, states, now)
	if held != 1 || len(got) != 4 {
		t.Fatalf("控えるのは recent の起こし直し 1 本だけのはず: held=%d %+v", held, got)
	}
	for _, a := range got {
		if a.Name == "recent" && a.Verb == "起こし直す" {
			t.Fatal("片付けて 10 分の起こし直しを控えなかった")
		}
	}
	if !strings.Contains(out.String(), "x/recent: 空きメモリが足りず") || !strings.Contains(out.String(), "あと 21 分") {
		t.Fatalf("控えたことを書いていない: %s", out.String())
	}
	if strings.Contains(out.String(), "past") || strings.Contains(out.String(), "other") {
		t.Fatalf("控えないものまで書いた: %s", out.String())
	}
}
