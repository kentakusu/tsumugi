package main

import (
	"bytes"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"
)

// 起き直したら: プロセスが入れ替わったら（startedAt が変わったら）「起き直したら」を届けに 1 件積む。
// 初めて見るとき・指示が無いとき・入れ替わっていないときは積まない。渡す前に重ねて起き直しても重ねない。
func TestOnRestartQueuesOncePerRestart(t *testing.T) {
	// 時刻の出し方が機の時間帯に頼らないことを、日本以外の時間帯に固定して確かめる（CI は UTC・手元は JST）
	defer func(l *time.Location) { time.Local = l }(time.Local)
	time.Local = time.FixedZone("UTC-5", -5*3600)
	dir := t.TempDir()
	af := affiliation{ID: "a", Path: filepath.Join(dir, "a", configFile), Sessions: []sessionSpec{
		{Name: "roll", OnRestart: "点呼して"}, // 指示あり・前の時刻あり
		{Name: "quiet"}, // 指示なし（対照）
		{Name: "fresh", OnRestart: "点呼して"}, // 指示ありだが前の時刻なし＝初めて見る（対照）
	}}
	os.MkdirAll(filepath.Join(dir, "a"), 0o700)
	states := map[string]affState{"a": {Sessions: map[string]sessionState{
		"roll": {SessionID: "R", StartedAt: 100}, "quiet": {SessionID: "Q", StartedAt: 100}, "fresh": {SessionID: "F"},
	}}}
	run := func(at int64) string {
		all := []agent{
			{Name: "roll", SessionID: "R", Pid: 1, StartedAt: at},
			{Name: "quiet", SessionID: "Q", Pid: 2, StartedAt: at},
			{Name: "fresh", SessionID: "F", Pid: 3, StartedAt: at},
		}
		var out bytes.Buffer
		if err := record(&out, []affiliation{af}, states, all); err != nil {
			t.Fatal(err)
		}
		return out.String()
	}
	queuedFor := func(name string) []queued {
		qs, err := loadQueue(af)
		if err != nil {
			t.Fatal(err)
		}
		var out []queued
		for _, q := range qs {
			if name == "" || q.Name == name {
				out = append(out, q)
			}
		}
		return out
	}

	// 入れ替わった: roll だけに 1 件
	out := run(200)
	qs := queuedFor("")
	if len(qs) != 1 || qs[0].Name != "roll" || !strings.HasPrefix(qs[0].Prompt, restartMark) || !strings.HasSuffix(qs[0].Prompt, "点呼して") {
		t.Fatalf("起き直した roll にだけ 1 件積むはず: %+v（出力 %q）", qs, out)
	}
	for _, n := range []string{"roll", "quiet", "fresh"} {
		if got := states["a"].Sessions[n].StartedAt; got != 200 {
			t.Fatalf("%s の起きた時刻を控えていない: %d", n, got)
		}
	}
	// 入れ替わっていない: 増えない
	run(200)
	if n := len(queuedFor("")); n != 1 {
		t.Fatalf("入れ替わっていないのに積んだ: %d 件", n)
	}
	// 渡す前にもう一度起き直した: 重ねない（時刻は進める）
	out = run(300)
	if n := len(queuedFor("roll")); n != 1 || !regexp.MustCompile(`a/roll: 起き直しました（[^）]*）。「起き直したら」はまだ渡していない`).MatchString(out) {
		t.Fatalf("まだ渡していない起き直しに重ねた: %d 件（出力 %q）", n, out)
	}
	if got := states["a"].Sessions["roll"].StartedAt; got != 300 {
		t.Fatalf("重ねなかったときも時刻は進めるはず: %d", got)
	}
	// 1 回目で時刻を控えた fresh は、2 回目の起き直しで積む。指示の無い quiet は積まない
	if n, m := len(queuedFor("fresh")), len(queuedFor("quiet")); n != 1 || m != 0 {
		t.Fatalf("fresh %d 件（1 のはず）・quiet %d 件（0 のはず）", n, m)
	}
	// 渡したあと（届け待ちが空）にまた起き直した: 1 件積む（重ねない判定が、渡したものまで止めていない対照）
	for _, q := range queuedFor("") {
		os.Remove(q.file)
	}
	run(400)
	if qs := queuedFor("roll"); len(qs) != 1 || !strings.Contains(qs[0].Prompt, "前は") {
		t.Fatalf("渡したあとの起き直しを積んでいない: %+v", qs)
	}
}

// 届けに積めなかったときは時刻を写さず、次の回にもう一度積みに行く。
func TestOnRestartRetriesWhenQueueFails(t *testing.T) {
	dir := t.TempDir()
	af := affiliation{ID: "a", Path: filepath.Join(dir, "a", configFile), Sessions: []sessionSpec{{Name: "roll", OnRestart: "点呼して"}}}
	os.MkdirAll(filepath.Join(dir, "a"), 0o700)
	// 届け待ちの置き場をファイルにして、読めない・書けないようにする
	if err := os.WriteFile(queuePath(af), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	states := map[string]affState{"a": {Sessions: map[string]sessionState{"roll": {SessionID: "R", StartedAt: 100}}}}
	all := []agent{{Name: "roll", SessionID: "R", Pid: 1, StartedAt: 200}}
	var out bytes.Buffer
	if err := record(&out, []affiliation{af}, states, all); err != nil {
		t.Fatal(err)
	}
	if got := states["a"].Sessions["roll"].StartedAt; got != 100 {
		t.Fatalf("積めなかったのに時刻を写した（次の回に積まなくなる）: %d", got)
	}
	if !strings.Contains(out.String(), "★") {
		t.Fatalf("積めなかったことを知らせていない: %q", out.String())
	}
	// 置き場が直れば、次の回に積む
	os.Remove(queuePath(af))
	record(&out, []affiliation{af}, states, all)
	if qs, _ := loadQueue(af); len(qs) != 1 || states["a"].Sessions["roll"].StartedAt != 200 {
		t.Fatalf("置き場が直ったあとに積んでいない: %+v %d", qs, states["a"].Sessions["roll"].StartedAt)
	}
}
