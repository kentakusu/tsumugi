package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func writeAff(t *testing.T, root, id, body string) {
	t.Helper()
	d := filepath.Join(root, id)
	if err := os.MkdirAll(d, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(d, configFile), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestLoadAffiliations(t *testing.T) {
	root := t.TempDir()
	writeAff(t, root, "jisha", `{"表示名":"自社","セッション":[{"名前":"jisha-main","作業フォルダ":"/w/main","最初の指示":"待機"}]}`)
	writeAff(t, root, "kojin", `{"表示名":"個人","セッション":[]}`)
	os.MkdirAll(filepath.Join(root, "所属じゃない"), 0o700) // 所属.json が無いフォルダは数えない

	affs, err := loadAffiliations(root)
	if err != nil {
		t.Fatal(err)
	}
	if len(affs) != 2 || affs[0].ID != "jisha" || affs[1].ID != "kojin" {
		t.Fatalf("所属の読み方が違う: %+v", affs)
	}
	if affs[0].Sessions[0].Name != "jisha-main" || affs[0].Label != "自社" {
		t.Fatalf("中身の読み方が違う: %+v", affs[0])
	}
}

func TestLoadAffiliationsMissingRoot(t *testing.T) {
	affs, err := loadAffiliations(filepath.Join(t.TempDir(), "無い"))
	if err != nil || len(affs) != 0 {
		t.Fatalf("置き場所が無いときは 0 件で通すはず: %v %v", affs, err)
	}
}

func TestLoadAffiliationRejects(t *testing.T) {
	cases := map[string]string{
		"知らないキー":   `{"表示名":"x","セッッション":[]}`,
		"名前が無い":    `{"表示名":"x","セッション":[{"作業フォルダ":"/w"}]}`,
		"名前が重複":    `{"表示名":"x","セッション":[{"名前":"a"},{"名前":"a"}]}`,
		"名前が数字だけ":  `{"表示名":"x","セッション":[{"名前":"12"}]}`,
		"JSON でない": `表示名: x`,
	}
	for name, body := range cases {
		t.Run(name, func(t *testing.T) {
			root := t.TempDir()
			writeAff(t, root, "a", body)
			if _, err := loadAffiliations(root); err == nil {
				t.Fatal("弾くはずが通った")
			}
		})
	}
}

func TestExpandHome(t *testing.T) {
	u, _ := os.UserHomeDir()
	if got := expandHome("~/w"); got != filepath.Join(u, "w") {
		t.Fatalf("~/w → %s", got)
	}
	if got := expandHome("/abs/w"); got != "/abs/w" {
		t.Fatalf("絶対パスは変えないはず: %s", got)
	}
}

// claude agents --json の実物（2.1.32x）の形。
const sampleAgents = `[
 {"pid":5044,"cwd":"/home/u","kind":"interactive","startedAt":1794413017874,"sessionId":"e96a","name":"kenta-8c","status":"busy"},
 {"pid":6001,"cwd":"/w/main","kind":"background","startedAt":1794413017875,"sessionId":"c773","name":"jisha-main","status":"idle"}
]`

func TestCompare(t *testing.T) {
	as, err := parseAgents([]byte(sampleAgents))
	if err != nil {
		t.Fatal(err)
	}
	affs := []affiliation{{ID: "jisha", Sessions: []sessionSpec{
		{Name: "jisha-main", Dir: "/w/main"},
		{Name: "jisha-sub", Dir: "/w/sub"},
	}}}
	rows := compare(affs, as)
	if len(rows) != 3 {
		t.Fatalf("3 行のはず: %+v", rows)
	}
	if rows[0].Name != "jisha-main" || rows[0].State != "idle" || rows[0].Kind != "background" {
		t.Fatalf("動いているものの対応が違う: %+v", rows[0])
	}
	if rows[1].Name != "jisha-sub" || rows[1].State != "" {
		t.Fatalf("動いていないものは State が空のはず: %+v", rows[1])
	}
	if rows[2].Name != "kenta-8c" || rows[2].Affiliation != "" || rows[2].Want {
		t.Fatalf("所属に無いものは最後に（所属なし）で出るはず: %+v", rows[2])
	}

	var buf bytes.Buffer
	printStatus(&buf, rows)
	for _, want := range []string{"所属", "jisha-main", "★動いていない", "（所属なし）"} {
		if !strings.Contains(buf.String(), want) {
			t.Fatalf("出力に %q が無い:\n%s", want, buf.String())
		}
	}
}

func TestParseAgentsBroken(t *testing.T) {
	if _, err := parseAgents([]byte("not json")); err == nil {
		t.Fatal("壊れた出力を通した")
	}
}

// job の記録の読み方を差し替える（名前 → 記録。無ければ「記録が無い」）。
func stubJobRecords(t *testing.T, recs map[string]jobRecord) {
	t.Helper()
	old := readJobRecord
	t.Cleanup(func() { readJobRecord = old })
	readJobRecord = func(id string) (jobRecord, bool) {
		j, ok := recs[id]
		return j, ok
	}
}

func TestPlan(t *testing.T) {
	stubJobRecords(t, map[string]jobRecord{"s-old": {Name: "a-old", NameSource: "user", State: "stopped", RespawnFlags: []string{"-n"}}})
	all := []agent{
		{Name: "a-run", Pid: 1, SessionID: "s-run", ID: "s-run"},
		{Name: "a-old", SessionID: "s-old"},                    // 止まっている
		{Name: "a-gone", Pid: 2, SessionID: "s-gone", ID: "g"}, // 設定から消えた
		{Name: "hand", Pid: 3, SessionID: "s-hand"},            // 手で開いたもの
	}
	affs := []affiliation{{ID: "x", Sessions: []sessionSpec{
		{Name: "a-run"},
		{Name: "a-old"},
		{Name: "a-new", Prompt: "待機", Permission: "dontAsk"},
		{Name: "a-copy", From: "s-hand"},
	}}}
	states := map[string]affState{"x": {Sessions: map[string]sessionState{
		"a-run": {SessionID: "s-run"}, "a-old": {SessionID: "s-old"}, "a-gone": {SessionID: "s-gone"},
	}}}
	acts := plan(affs, states, all)
	got := map[string]action{}
	for _, a := range acts {
		got[a.Name] = a
	}
	if _, ok := got["a-run"]; ok || len(acts) != 4 {
		t.Fatalf("やることが違う: %+v", acts)
	}
	if a := got["a-old"]; a.Verb != "起こし直す" || strings.Join(a.Args, " ") != "respawn s-old" {
		t.Fatalf("起こし直しは claude respawn のはず: %+v", a)
	}
	if a := strings.Join(got["a-new"].Args, " "); !strings.Contains(a, "-n a-new") || !strings.Contains(a, `"autoMemoryEnabled":false`) || !strings.Contains(a, `"TSUMUGI_SESSION":"a-new"`) || !strings.Contains(a, "tsumugi yui") ||
		!strings.Contains(a, "--permission-mode dontAsk") || !strings.HasSuffix(a, "待機") {
		t.Fatalf("新しく起こす引数が違う: %s", a)
	}
	if a := got["a-copy"]; a.Verb != "写して起こす" || !strings.HasSuffix(strings.Join(a.Args, " "), "--resume s-hand") {
		t.Fatalf("写しの引数が違う: %+v", a)
	}
	if a := got["a-gone"]; a.Verb != "止める" || strings.Join(a.Args, " ") != "stop g" {
		t.Fatalf("要らなくなったものは止めるはず: %+v", a)
	}
	if _, ok := got["hand"]; ok {
		t.Fatal("手で開いたものに触った")
	}
}

func TestInstallFiles(t *testing.T) {
	e := installEnv{Exe: "/opt/my tools/tsumugi", Path: "/a:/b", LogFile: "/h/.tsumugi/run.log"}
	fs := systemdFiles("/u", e)
	if len(fs) != 2 || !strings.Contains(fs[0].Body, `ExecStart="/opt/my tools/tsumugi" run`) ||
		!strings.Contains(fs[0].Body, "KillMode=process") || !strings.Contains(fs[0].Body, "Environment=PATH=/a:/b") {
		t.Fatalf("service が違う:\n%s", fs[0].Body)
	}
	if !strings.Contains(fs[1].Body, "OnUnitInactiveSec=5min") {
		t.Fatalf("timer が違う:\n%s", fs[1].Body)
	}
	e.Exe = "/x/<t>&"
	if f := launchdFile("/L", e); !strings.Contains(f.Body, "<string>/x/&lt;t&gt;&amp;</string>") || !strings.HasSuffix(f.Path, ".plist") {
		t.Fatalf("plist のエスケープが違う:\n%s", f.Body)
	}
	if a := strings.Join(schtasksArgs(installEnv{Exe: `C:\t\tsumugi.exe`}), " "); !strings.Contains(a, `/TR C:\Windows\System32\conhost.exe --headless "C:\t\tsumugi.exe" run`) {
		t.Fatalf("schtasks の引数が違う: %s", a)
	}
}

func TestListAndOnly(t *testing.T) {
	all := []agent{
		{Name: "a", ID: "old", SessionID: "A-OLD", StartedAt: 1},
		{Name: "a", ID: "new", SessionID: "A-NEW", StartedAt: 2, Pid: 9, Status: "idle"},
		{Name: "b", ID: "b1", SessionID: "B1", StartedAt: 1},
	}
	affs := []affiliation{{ID: "x", Sessions: []sessionSpec{{Name: "a"}, {Name: "b"}}}}
	var buf bytes.Buffer
	printList(&buf, affs, all)
	// 控えが無ければ、同じ名前で動いているもの（a は new）・いちばん新しいもの（b は b1）を紡のセッションとして出す
	if out := buf.String(); !regexpRow(out, "1", "a", "idle", "new", "x/a") || !regexpRow(out, "2", "b", "止まっている", "b1", "x/b") || !regexpRow(out, "-", "a", "止まっている", "old", "（紡の外）") {
		t.Fatalf("list が違う:\n%s", out)
	}
	// 1 本だけ起こすときは、ほかのセッションを止めない
	st := map[string]affState{"x": {Sessions: map[string]sessionState{"b": {SessionID: "b1"}, "c": {SessionID: "c1"}}}}
	acts := plan([]affiliation{onlySession(affs[0], affs[0].Sessions[1])}, st, all)
	if len(acts) != 1 || acts[0].Name != "b" || acts[0].Verb != "起こし直す" {
		t.Fatalf("絞ったときのやることが違う: %+v", acts)
	}
}

// 一覧の 1 行に、並べた語が順に（空白で区切られて）入っているか。
func regexpRow(out string, words ...string) bool {
	for _, line := range strings.Split(out, "\n") {
		f := strings.Fields(line)
		i := 0
		for _, x := range f {
			if i < len(words) && x == words[i] {
				i++
			}
		}
		if i == len(words) {
			return true
		}
	}
	return false
}

func TestResolveName(t *testing.T) {
	affs := []affiliation{
		{ID: "a", Sessions: []sessionSpec{{Name: "x"}, {Name: "y"}}},
		{ID: "b", Sessions: []sessionSpec{{Name: "z"}}},
	}
	for arg, want := range map[string]string{"1": "x", "3": "z", "y": "y"} {
		if got, err := resolveName(affs, arg); err != nil || got != want {
			t.Fatalf("%s → %s %v（%s のはず）", arg, got, err, want)
		}
	}
	if _, err := resolveName(affs, "4"); err == nil {
		t.Fatal("無い番号を通した")
	}
}

func TestMachine(t *testing.T) {
	affs := []affiliation{{ID: "x", Sessions: []sessionSpec{
		{Name: "here", Prompt: "p"},
		{Name: "there", Machine: "other-pc", Prompt: "p"},
	}}}
	st := map[string]affState{"x": {Sessions: map[string]sessionState{"there": {SessionID: "s1"}}}}
	acts := planOn("my-pc", affs, st, nil)
	if len(acts) != 1 || acts[0].Name != "here" {
		t.Fatalf("よそのマシンのものは起こさず止めないはず: %+v", acts)
	}
	var buf bytes.Buffer
	printListOn(&buf, "my-pc", affs, nil)
	if out := buf.String(); !strings.Contains(out, "my-pc") || !strings.Contains(out, "（よそのマシン）") || !strings.Contains(out, "other-pc") {
		t.Fatalf("list にマシンが出ていない:\n%s", out)
	}
}

// 偽のデーモン: 長さの行＋本文を読み、決まった返りを返す。
func TestYuiAsk(t *testing.T) {
	c, d := net.Pipe()
	got := make(chan []string, 1)
	go func() {
		r := bufio.NewReader(d)
		var qs []string
		for i := 0; i < 3; i++ {
			var n int
			if _, err := fmt.Fscanf(r, "%d\n", &n); err != nil {
				break
			}
			b := make([]byte, n)
			io.ReadFull(r, b)
			qs = append(qs, string(b))
			end := `{"kind":"end","rc":0}`
			if i == 2 {
				end = `{"kind":"end","rc":0,"cut":true}` // rc=0 でも打ち切りは失敗に数える
			}
			fmt.Fprintf(d, "{\"kind\":\"node\",\"label\":\"x\"}\n%s\n", end)
		}
		got <- qs
		d.Close()
	}()
	var out bytes.Buffer
	ok, err := yuiAsk(c, &out, "", `a/b"c@m`, []string{"一覧 (決定:)", "壊れた"})
	if err != nil || ok {
		t.Fatalf("2 件目の打ち切り（cut）で ok=false のはず: %v %v", ok, err)
	}
	qs := <-got
	if len(qs) != 3 || qs[0] != `名乗る "a/b\"c@m"` || qs[1] != "一覧 (決定:)" {
		t.Fatalf("送ったものが違う: %q", qs)
	}
	if strings.Count(out.String(), "node") != 2 {
		t.Fatalf("問い合わせの返りだけ出すはず（名乗りの返りは出さない）:\n%s", out.String())
	}
}

func TestCron(t *testing.T) {
	c, err := parseCron("0 9,13,18 * * 1-5")
	if err != nil {
		t.Fatal(err)
	}
	mon := time.Date(2026, 11, 16, 13, 0, 0, 0, time.Local) // 月曜
	if !c.match(mon) || c.match(mon.Add(time.Minute)) || c.match(mon.AddDate(0, 0, -1)) {
		t.Fatal("cron の当たりが違う")
	}
	for _, bad := range []string{"0 9 * *", "61 * * * *", "x * * * *", "*/0 * * * *"} {
		if _, err := parseCron(bad); err == nil {
			t.Fatalf("%q を通した", bad)
		}
	}
	if c, _ := parseCron("*/15 * * * 7"); !c.match(time.Date(2026, 11, 15, 10, 45, 0, 0, time.Local)) {
		t.Fatal("*/15 と日曜=7 が効いていない")
	}
}

func TestDueDeliveries(t *testing.T) {
	now := time.Date(2026, 11, 16, 13, 3, 0, 0, time.Local)
	affs := []affiliation{{ID: "x", Sessions: []sessionSpec{
		{Name: "a", Schedules: []scheduleSpec{
			{Cron: "0 13 * * *", Prompt: "昼"},
			{Cron: "0 9 * * *", Prompt: "朝"}, // 4 時間前＝猶予の外
			{Once: "2026-11-16 12:30", Prompt: "一度"},
		}},
		{Name: "never", Schedules: []scheduleSpec{{Cron: "0 13 * * *", Prompt: "p"}}},
	}}}
	st := map[string]affState{"x": {Sessions: map[string]sessionState{"a": {SessionID: "sa"}}}}
	ds := dueDeliveries("m", affs, st, []agent{{Name: "a", Pid: 1, ID: "ia", Status: "idle", StartedAt: 1}}, now)
	if len(ds) != 1 || ds[0].Prompt != "【定時】昼\n【定時】一度" || ds[0].Running == nil || len(ds[0].Keys) != 2 {
		t.Fatalf("届けるものが違う: %+v", ds)
	}
	// 届けたあとは、同じ発火を二度届けない
	ss := st["x"].Sessions["a"]
	ss.Delivered = ds[0].Keys
	st["x"].Sessions["a"] = ss
	if ds := dueDeliveries("m", affs, st, nil, now.Add(time.Minute)); len(ds) != 0 {
		t.Fatalf("二度届けている: %+v", ds)
	}
}

func TestThisMachineOrder(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("TSUMUGI_HOME", dir)
	t.Setenv("TSUMUGI_MACHINE", "")
	t.Setenv("WSL_DISTRO_NAME", "D")
	h, _ := os.Hostname()
	if got := thisMachine(); got != h+"/D" {
		t.Fatalf("環境から: %q", got)
	}
	if err := os.WriteFile(filepath.Join(dir, globalFile), []byte(`{"マシン":"m/1"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("WSL_DISTRO_NAME", "")
	if got := thisMachine(); got != "m/1" {
		t.Fatalf("紡.json から: %q", got)
	}
	if machineUnpinnedOnWSL() {
		t.Fatal("決め打ちしてあるのに知らせる")
	}
	t.Setenv("TSUMUGI_MACHINE", "env/2")
	if got := thisMachine(); got != "env/2" {
		t.Fatalf("環境変数が先: %q", got)
	}
}

func TestWatch(t *testing.T) {
	t.Setenv("TSUMUGI_MACHINE", "m")
	af := affiliation{ID: "a", Sessions: []sessionSpec{{Name: "s"}}, Watch: watchSpec{Blocked: "10m"}}
	states := map[string]affState{"a": {Sessions: map[string]sessionState{"s": {SessionID: "X"}}}}
	all := []agent{{Name: "s", SessionID: "X", Pid: 1, StartedAt: 1, State: "blocked", Status: "waiting"}}
	t0 := time.Date(2026, 11, 17, 9, 0, 0, 0, time.Local)
	var out bytes.Buffer
	watch(&out, []affiliation{af}, states, all, t0, false)
	if w := states["a"].Sessions["s"].Watch; w == nil || w.State != "blocked" {
		t.Fatalf("様子を控えていない: %+v", w)
	}
	watch(&out, []affiliation{af}, states, all, t0.Add(5*time.Minute), false)
	if out.Len() != 0 {
		t.Fatalf("早すぎる知らせ: %s", out.String())
	}
	watch(&out, []affiliation{af}, states, all, t0.Add(11*time.Minute), false)
	if !strings.Contains(out.String(), "blocked のまま") || !states["a"].Sessions["s"].Watch.Notified {
		t.Fatalf("知らせていない: %q", out.String())
	}
	out.Reset()
	watch(&out, []affiliation{af}, states, all, t0.Add(20*time.Minute), false)
	if out.Len() != 0 {
		t.Fatalf("同じ続きで 2 度知らせた: %s", out.String())
	}
	all[0].State, all[0].Status = "working", "idle"
	watch(&out, []affiliation{af}, states, all, t0.Add(21*time.Minute), false)
	if w := states["a"].Sessions["s"].Watch; w.State != "idle" || w.Notified {
		t.Fatalf("様子が変わったのに数え直していない（state working・status idle は idle）: %+v", w)
	}
}

func TestDeliverQueue(t *testing.T) {
	// Claude Code が設定を覚えている会話（付け直しの場合は TestDeliverPromptRefit）
	stubJobRecords(t, map[string]jobRecord{"X": {Name: "s", NameSource: "user", State: "stopped", RespawnFlags: []string{"-n"}}})
	t.Setenv("TSUMUGI_MACHINE", "m")
	resumeWait, stopSettle = 0, 0
	defer func() { resumeWait, stopSettle = 15*time.Second, 3*time.Second }()
	dir := t.TempDir()
	af := affiliation{ID: "a", Path: filepath.Join(dir, "a", configFile), Sessions: []sessionSpec{{Name: "s", Dir: dir}}}
	now := time.Now()
	if _, err := enqueue(af, "s", "一つ目", now); err != nil {
		t.Fatal(err)
	}
	if _, err := enqueue(af, "s", "二つ目", now.Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	var calls [][]string
	old := runClaudeIn
	defer func() { runClaudeIn = old }()
	runClaudeIn = func(d string, args ...string) ([]byte, error) {
		calls = append(calls, args)
		if len(args) > 0 && args[0] == "agents" {
			return []byte("[]"), nil
		}
		return nil, nil
	}
	states := map[string]affState{"a": {Sessions: map[string]sessionState{"s": {SessionID: "X"}}}}
	// 作業中なら渡さない
	busy := []agent{{Name: "s", SessionID: "X", Pid: 1, StartedAt: 1, Status: "busy"}}
	var out bytes.Buffer
	if ok, err := deliverQueue(&out, []affiliation{af}, states, busy, now, false); err != nil || ok {
		t.Fatalf("作業中に渡した: %v %v", ok, err)
	}
	if qs, _ := loadQueue(af); len(qs) != 2 {
		t.Fatalf("届け待ちが減った: %d", len(qs))
	}
	// 止まっていれば、まとめて 1 回で渡し、届け待ちを消す
	ok, err := deliverQueue(&out, []affiliation{af}, states, nil, now, false)
	if err != nil || !ok {
		t.Fatalf("渡していない: %v %v %s", ok, err, out.String())
	}
	var last []string
	for _, c := range calls {
		if len(c) > 0 && c[0] == "--bg" {
			last = c
		}
	}
	if last == nil || last[0] != "--bg" || last[2] != "X" || !strings.Contains(last[3], "一つ目") || !strings.Contains(last[3], "二つ目") {
		t.Fatalf("渡し方が違う: %q", last)
	}
	if qs, _ := loadQueue(af); len(qs) != 0 {
		t.Fatalf("届け待ちが残った: %d", len(qs))
	}
	// 古すぎるものは諦める
	if _, err := enqueue(af, "s", "古い", now.Add(-25*time.Hour)); err != nil {
		t.Fatal(err)
	}
	out.Reset()
	if _, err := deliverQueue(&out, []affiliation{af}, states, nil, now, false); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "諦めずに置いておきます") {
		t.Fatalf("知らせ先が無いのに黙って諦めた: %s", out.String())
	}
	// 知らせ先があれば、諦めて知らせる
	af.Watch.Notify = []string{"true"}
	if _, err := enqueue(af, "s", "古い2", now.Add(-26*time.Hour)); err != nil {
		t.Fatal(err)
	}
	out.Reset()
	if _, err := deliverQueue(&out, []affiliation{af}, states, nil, now, false); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "諦めました") {
		t.Fatalf("知らせ先があるのに諦めていない: %s", out.String())
	}
}

func TestLockHome(t *testing.T) {
	dir := t.TempDir()
	unlock, err := lockHome(dir, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := lockHome(dir, 0); err == nil {
		t.Fatal("2 つ目も錠が取れた")
	}
	unlock()
	if u, err := lockHome(dir, 0); err != nil {
		t.Fatal("外したあとに取れない:", err)
	} else {
		u()
	}
}

func TestStaleSessions(t *testing.T) {
	inst := time.Date(2026, 11, 17, 7, 16, 0, 0, time.Local)
	af := affiliation{ID: "a", Sessions: []sessionSpec{{Name: "old"}, {Name: "new"}, {Name: "busy"}, {Name: "hand"}}}
	states := map[string]affState{"a": {Sessions: map[string]sessionState{"old": {SessionID: "O"}, "new": {SessionID: "N"}, "busy": {SessionID: "B"}}}}
	before, after := inst.Add(-time.Hour).UnixMilli(), inst.Add(time.Minute).UnixMilli()
	all := []agent{
		{Name: "old", SessionID: "O", Pid: 1, StartedAt: before, Status: "idle"},
		{Name: "new", SessionID: "N", Pid: 2, StartedAt: after, Status: "idle"},
		{Name: "busy", SessionID: "B", Pid: 3, StartedAt: before, Status: "busy"},
		{Name: "hand", SessionID: "H", Pid: 4, StartedAt: before, Status: "idle"}, // 紡が起こしていない
	}
	got := staleSessions("", []affiliation{af}, states, all, inst)
	if len(got) != 1 || got[0].Name != "old" {
		t.Fatalf("入れ直すのは old だけのはず: %+v", got)
	}
}

func TestDiffSnap(t *testing.T) {
	prev := schemaSnap{Keys: map[string]string{"a": "", "b": ""}}
	cur := schemaSnap{Keys: map[string]string{"a": "", "c": "新しい"}}
	d := diffSnap(prev, cur)
	if !strings.Contains(d, "+ c  新しい") || !strings.Contains(d, "- b") {
		t.Fatalf("増減が出ない: %q", d)
	}
	if diffSnap(schemaSnap{}, cur) != "" {
		t.Fatal("初回（前が空）に全部を「増えた」と言った")
	}
}

func TestSkipResumed(t *testing.T) {
	resumed = map[string]bool{"a": true}
	defer func() { resumed = map[string]bool{} }()
	got := skipResumed([]action{{Name: "a", Verb: "起こし直す"}, {Name: "b", Verb: "起こし直す"}, {Name: "a", Verb: "止める"}})
	if len(got) != 2 || got[0].Name != "b" || got[1].Verb != "止める" {
		t.Fatalf("同じ run で起こしたものを、もう一度起こそうとした: %+v", got)
	}
}

func TestParseTag(t *testing.T) {
	at, short, ok := parseTag("r20261117-224316-b842d0d")
	if !ok || short != "b842d0d" || !at.Equal(time.Date(2026, 11, 17, 22, 43, 16, 0, time.UTC)) {
		t.Fatalf("読めない: %v %q %v", at, short, ok)
	}
	if _, _, ok := parseTag("v1.0.0"); ok {
		t.Fatal("別の形のタグを読んだ")
	}
}

func TestTrackByID(t *testing.T) {
	states := map[string]affState{"a": {Sessions: map[string]sessionState{"s": {SessionID: "NEW"}}}}
	learnIDs(states)
	defer func() { knownIDs = map[string]string{} }()
	all := []agent{{Name: "中身から付いた名前", SessionID: "NEW", Pid: 9, StartedAt: 5}}
	if a, ok := newestRunning(all, "s"); !ok || a.SessionID != "NEW" {
		t.Fatalf("名前が変わった写しを、控えた ID で見つけられない: %+v", a)
	}
	af := affiliation{ID: "a", Sessions: []sessionSpec{{Name: "s"}}}
	if acts := planOn("", []affiliation{af}, states, all); len(acts) != 0 {
		t.Fatalf("名前が変わっただけのものを起こし直そうとした: %+v", acts)
	}
}

func TestAdoptCopy(t *testing.T) {
	stubTranscripts(t, "COPY") // 写しに会話の中身がある（中身が無いときは TestAdoptCopySkipsEmpty）
	old := runClaudeIn
	defer func() { runClaudeIn = old; resumeWait = 15 * time.Second }()
	resumeWait = 0
	t0 := time.Now()
	runClaudeIn = func(d string, args ...string) ([]byte, error) {
		return []byte(fmt.Sprintf(`[{"name":"ai-title","sessionId":"COPY","pid":7,"cwd":"/w","startedAt":%d}]`, t0.Add(time.Second).UnixMilli())), nil
	}
	if id := adoptCopy(delivery{Name: "s", Dir: "/w", SessionID: "OLD"}, t0); id != "COPY" {
		t.Fatalf("写しを引き取れない: %q", id)
	}
	if knownIDs["s"] != "COPY" {
		t.Fatal("引き取った ID を覚えていない")
	}
	knownIDs = map[string]string{}
}

func TestRecordSkipsUnmanaged(t *testing.T) {
	dir := t.TempDir()
	af := affiliation{ID: "a", Path: filepath.Join(dir, "a", configFile), Sessions: []sessionSpec{{Name: "s"}}}
	os.MkdirAll(filepath.Join(dir, "a"), 0o700)
	states := map[string]affState{"a": {Sessions: map[string]sessionState{}}}
	all := []agent{{Name: "s", SessionID: "HAND", Pid: 1, StartedAt: 1}}
	startedNow = map[string]bool{}
	if err := record(io.Discard, []affiliation{af}, states, all); err != nil {
		t.Fatal(err)
	}
	if _, ok := states["a"].Sessions["s"]; ok {
		t.Fatal("手で開いた同名のセッションを控えた")
	}
	startedNow["s"] = true
	defer func() { startedNow = map[string]bool{} }()
	record(io.Discard, []affiliation{af}, states, all)
	if states["a"].Sessions["s"].SessionID != "HAND" {
		t.Fatal("この run で起こしたものを控えていない")
	}
}

func TestIdleBlockedIsNotStuck(t *testing.T) {
	if agentState(agent{State: "blocked", Status: "idle"}) == "blocked" {
		t.Fatal("ターンが終わって人を待っているだけのものを、止まりと数えた")
	}
}

func TestLastDueWithin(t *testing.T) {
	now := time.Date(2026, 11, 21, 9, 0, 0, 0, time.Local)
	if d := lastDueWithin("30 5 * * *", now, 24*time.Hour); !d.Equal(time.Date(2026, 11, 21, 5, 30, 0, 0, time.Local)) {
		t.Fatalf("寝ていて逃した 05:30 を追いかけない: %v", d)
	}
	if d := lastDueWithin("30 5 * * *", now, time.Hour); !d.IsZero() {
		t.Fatalf("幅の外を拾った: %v", d)
	}
}

func TestStepStreamsLines(t *testing.T) {
	if _, err := exec.LookPath("sh"); err != nil {
		t.Skip("sh が無い土台（Windows など）")
	}
	var out bytes.Buffer
	if !step(&out, false, "sh", "-c", `printf 'alpha\rbeta\n-\n\\\ngamma\ngamma\n'`) {
		t.Fatal("失敗した")
	}
	got := out.String()
	for _, want := range []string{"] alpha\n", "] beta\n", "] gamma\n", "かかった"} {
		if !strings.Contains(got, want) {
			t.Fatalf("%q が無い: %s", want, got)
		}
	}
	if strings.Count(got, "] gamma\n") != 1 {
		t.Fatalf("同じ行が続いたのを落としていない: %s", got)
	}
}

// チャネルの試験でソケットを置く親。UNIX ソケットのパスは約 104〜108 バイトまでなので、
// 長くなりがちな t.TempDir()（macOS は /var/folders/…）でなく短い所に置く。
// ★Windows では "/tmp" は「いまのドライブの \tmp」になり、C: から流すと C:\tmp が無くて落ちる
// （2026-11-22 実測・D: は D:\tmp が在って通っていた）。Windows は OS の一時フォルダ（ドライブに依らない）。
func sockTempBase() string {
	if runtime.GOOS == "windows" {
		return os.TempDir()
	}
	return "/tmp"
}

func TestChannelDeliver(t *testing.T) {
	dir, err := os.MkdirTemp(sockTempBase(), "tsch")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)
	t.Setenv("TSUMUGI_HOME", dir)
	got := make(chan map[string]any, 1)
	go channelListen("a", "s", func(v any) { got <- v.(map[string]any) })
	p := channelSock(dir, "a", "s")
	for i := 0; i < 50; i++ {
		if _, err := os.Stat(p); err == nil {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	ok, err := channelDeliver(dir, "a", "s", "【定時】ためし")
	if !ok || err != nil {
		t.Fatalf("渡せない: %v %v", ok, err)
	}
	m := <-got
	if m["method"] != "notifications/claude/channel" || !strings.Contains(fmt.Sprint(m["params"]), "【定時】ためし") {
		t.Fatalf("流したものが違う: %v", m)
	}
	if ok, _ := channelDeliver(dir, "a", "無い", "x"); ok {
		t.Fatal("ソケットが無いのに渡せたことにした")
	}
}

func TestChannelDoesNotStealLiveSocket(t *testing.T) {
	dir, err := os.MkdirTemp(sockTempBase(), "tsch")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)
	t.Setenv("TSUMUGI_HOME", dir)
	first := make(chan map[string]any, 2)
	second := make(chan map[string]any, 2)
	go channelListen("a", "s", func(v any) { first <- v.(map[string]any) })
	p := channelSock(dir, "a", "s")
	for i := 0; i < 50; i++ {
		if _, err := os.Stat(p); err == nil {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	channelListen("a", "s", func(v any) { second <- v.(map[string]any) }) // すぐ戻る（奪わない）
	if ok, err := channelDeliver(dir, "a", "s", "x"); !ok || err != nil {
		t.Fatalf("渡せない: %v %v", ok, err)
	}
	select {
	case <-first:
	case <-second:
		t.Fatal("あとから起きた側がソケットを奪った")
	case <-time.After(2 * time.Second):
		t.Fatal("どちらにも届かない")
	}
}

func TestCleanEnv(t *testing.T) {
	got := cleanEnv([]string{"A=1", "TSUMUGI_SESSION=x", "TSUMUGI_AFFILIATION=y", "TSUMUGI_HOME=/h"})
	if strings.Join(got, ",") != "A=1,TSUMUGI_HOME=/h" {
		t.Fatalf("名乗りの環境変数が残った: %v", got)
	}
}

func TestAlignSettings(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "settings.json")
	os.WriteFile(p, []byte(`{"hooks":{"Stop":[]},"permissions":{"defaultMode":"default","deny":["X"]},"verbose":true}`), 0o600)
	base := map[string]any{"permissions": map[string]any{"defaultMode": "bypassPermissions"}, "verbose": true, "autoMemoryEnabled": false}
	var out bytes.Buffer
	// 許しが無ければ、ずれを出すだけ
	if n, err := alignSettings(&out, base, p, nil, false, dir); err != nil || n != 0 || !strings.Contains(out.String(), "ずれ: autoMemoryEnabled") {
		t.Fatalf("許し無しで書き換えた、またはずれを出さない: %d %v %s", n, err, out.String())
	}
	// 1 つだけ許す
	out.Reset()
	if n, _ := alignSettings(&out, base, p, []string{"autoMemoryEnabled"}, false, dir); n != 1 {
		t.Fatalf("許した 1 つを合わせない: %d %s", n, out.String())
	}
	b, _ := os.ReadFile(p)
	var m map[string]any
	json.Unmarshal(b, &m)
	if m["autoMemoryEnabled"] != false || m["permissions"].(map[string]any)["defaultMode"] != "default" {
		t.Fatalf("許していない鍵まで変えた: %s", b)
	}
	if _, ok := m["hooks"]; !ok || len(m["permissions"].(map[string]any)["deny"].([]any)) != 1 {
		t.Fatalf("基本の値に無い鍵を壊した: %s", b)
	}
	// 全部許す
	out.Reset()
	alignSettings(&out, base, p, []string{"*"}, false, dir)
	b, _ = os.ReadFile(p)
	json.Unmarshal(b, &m)
	if m["permissions"].(map[string]any)["defaultMode"] != "bypassPermissions" {
		t.Fatalf("* で合わせない: %s", b)
	}
	if lb, _ := os.ReadFile(filepath.Join(dir, "設定そろえの記録.log")); !strings.Contains(string(lb), "permissions.defaultMode: \"default\" → \"bypassPermissions\"") {
		t.Fatalf("記録に前と後が無い: %s", lb)
	}
}

func TestAlignKeepsSymlinkAndOrder(t *testing.T) {
	dir := t.TempDir()
	repo := filepath.Join(dir, "repo")
	os.MkdirAll(repo, 0o700)
	target := filepath.Join(repo, "settings.json")
	os.WriteFile(target, []byte("{\n  \"zeta\": 1,\n  \"hooks\": {\"Stop\": []},\n  \"alpha\": true\n}\n"), 0o664)
	link := filepath.Join(dir, "settings.json")
	if err := os.Symlink(target, link); err != nil {
		t.Skip("symlink が作れない土台")
	}
	var out bytes.Buffer
	if n, err := alignSettings(&out, map[string]any{"verbose": true}, link, []string{"*"}, false, dir); n != 1 || err != nil {
		t.Fatalf("合わせない: %d %v", n, err)
	}
	if fi, _ := os.Lstat(link); fi.Mode()&os.ModeSymlink == 0 {
		t.Fatal("symlink が普通のファイルに置き換わった")
	}
	b, _ := os.ReadFile(target)
	s := string(b)
	if !(strings.Index(s, "zeta") < strings.Index(s, "hooks") && strings.Index(s, "hooks") < strings.Index(s, "alpha") && strings.Index(s, "alpha") < strings.Index(s, "verbose")) {
		t.Fatalf("鍵の順が変わった: %s", s)
	}
	if m, _ := filepath.Glob(filepath.Join(repo, "*.bak-*")); len(m) != 0 {
		t.Fatal("控えをリポジトリの中に置いた")
	}
}

func TestLoadGlobalToleratesUnknownKey(t *testing.T) {
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, globalFile), []byte(`{"マシン":"m/1","未来の鍵":[1],"結":{"アドレス":"127.0.0.1:1"}}`), 0o600)
	g, err := loadGlobal(dir)
	if err != nil || g.Machine != "m/1" || g.Yui.Addr != "127.0.0.1:1" {
		t.Fatalf("知らない鍵があると、ほかの鍵まで読めない: %+v %v", g, err)
	}
	os.WriteFile(filepath.Join(dir, globalFile), []byte(`{"マシン":`), 0o600)
	if _, err := loadGlobal(dir); err == nil {
		t.Fatal("壊れた JSON を通した")
	}
}

func TestChannelSelfHeals(t *testing.T) {
	dir, err := os.MkdirTemp(sockTempBase(), "tsch")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)
	t.Setenv("TSUMUGI_HOME", dir)
	got := make(chan map[string]any, 2)
	go channelListenEvery("a", "s", func(v any) { got <- v.(map[string]any) }, 100*time.Millisecond)
	p := channelSock(dir, "a", "s")
	for i := 0; i < 50; i++ {
		if _, err := os.Stat(p); err == nil {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	os.Remove(p) // ほかのセッションに奪われて落ちたのと同じ（ファイルが自分を指さない）
	time.Sleep(500 * time.Millisecond)
	if ok, err := channelDeliver(dir, "a", "s", "x"); !ok || err != nil {
		t.Fatalf("作り直していない: %v %v", ok, err)
	}
	<-got
}

func TestYuiAskSendsSecretFirst(t *testing.T) {
	for _, pass := range []bool{true, false} {
		c, d := net.Pipe()
		got := make(chan []string, 1)
		go func() {
			r := bufio.NewReader(d)
			var qs []string
			for i := 0; i < 3; i++ {
				var n int
				if _, err := fmt.Fscanf(r, "%d\n", &n); err != nil {
					break
				}
				b := make([]byte, n)
				io.ReadFull(r, b)
				qs = append(qs, string(b))
				if i == 0 && !pass {
					// デーモンの返した文に合言葉の値が混ざっていても、紡は値を出さずに文だけ添える
					fmt.Fprint(d, `{"kind":"error","text":"知らない言葉です: 合言葉 ひみつひみつひみつひみつ"}`+"\n")
					fmt.Fprint(d, `{"kind":"end","rc":2}`+"\n")
					break
				}
				fmt.Fprint(d, `{"kind":"end","rc":0}`+"\n")
			}
			got <- qs
			d.Close()
		}()
		var out bytes.Buffer
		ok, err := yuiAsk(c, &out, "ひみつひみつひみつひみつ", "n@m", []string{"一覧 (決定:)"})
		qs := <-got
		if qs[0] != "合言葉 ひみつひみつひみつひみつ" {
			t.Fatalf("最初に合言葉を送っていない: %q", qs)
		}
		if pass && (!ok || err != nil || len(qs) != 3 || qs[1] != `名乗る "n@m"`) {
			t.Fatalf("合言葉が通ったのに続かない: %v %v %q", ok, err, qs)
		}
		if !pass && (ok || err == nil || len(qs) != 1) {
			t.Fatalf("合言葉が通らないのに続けた: %v %v %q", ok, err, qs)
		}
		// 「値が違う」と「この口は合言葉を見ない」を人が見分けられるよう、結の返した文を添える（値は伏せる）
		if !pass && (!strings.Contains(err.Error(), "知らない言葉です") || strings.Contains(err.Error(), "ひみつ")) {
			t.Fatalf("結の返した文を添えていない、または合言葉の値を出した: %v", err)
		}
		if strings.Contains(out.String(), "ひみつ") {
			t.Fatal("合言葉を出力に出した")
		}
	}
}

// testHelperEnv が立っていたら、テストのバイナリは試験を走らせず小さな道具として振る舞う。
// 外のコマンド（echo・sh）は土台によって在ったり無かったりするので、子プロセスの試験はこれを呼ぶ。
const testHelperEnv = "TSUMUGI_TEST_HELPER"

func TestMain(m *testing.M) {
	// この機の本物の daemon.log を読まない（立ち上がった直後だと試験の結果が揺れる）。読み方は TestReadDaemonStartedAt
	daemonStartedAt = func() (time.Time, bool) { return time.Time{}, false }
	lowMemRetired = func() map[string]time.Time { return nil } // 同じく。読み方は TestParseLowMemRetired
	// この機の本物の管理設定（チャネルの許可）を読まない。既定は「許可あり」に固定する
	// （許可のある Windows では通り、許可の無い CI の Linux では落ちた・2026-12-07）。
	// 許可が無いときの試験は TestChannelNeedsPolicy が自分で置き場を差し替える。
	polFile := ""
	if pol, err := os.CreateTemp("", "tsumugi-test-policy-*.json"); err == nil {
		pol.WriteString(channelPolicy)
		pol.Close()
		polFile = pol.Name()
		channelPolicyPaths = func() []string { return []string{polFile} }
	}
	// この機の本物の手元（紡.json のチャネルなど）を読まない。手元を使う試験は自分で TSUMUGI_HOME を決める
	tmpHome := ""
	if os.Getenv(testHelperEnv) == "" {
		if d, err := os.MkdirTemp("", "tsumugi-test-home"); err == nil {
			os.Setenv("TSUMUGI_HOME", d)
			tmpHome = d
		}
	}
	switch os.Getenv(testHelperEnv) {
	case "":
	case "echo":
		fmt.Println(strings.Join(os.Args[1:], " "))
		os.Exit(0)
	default:
		fmt.Fprintln(os.Stderr, "知らない helper:", os.Getenv(testHelperEnv))
		os.Exit(2)
	}
	code := m.Run()
	if tmpHome != "" {
		os.RemoveAll(tmpHome)
	}
	if polFile != "" {
		os.Remove(polFile)
	}
	os.Exit(code)
}

func TestYuiSecretSources(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("TSUMUGI_HOME", dir)
	t.Setenv("TSUMUGI_YUI_SECRET_FILE", "")
	sf := filepath.Join(dir, "s")
	os.WriteFile(sf, []byte("abcdefghijklmnopq\n"), 0o600)
	sfj, _ := json.Marshal(sf) // ★Windows のパスの \ を JSON として逃がす（yui-windows の指摘）
	os.WriteFile(filepath.Join(dir, globalFile), []byte(`{"結":{"アドレス":"x","合言葉ファイル":`+string(sfj)+`}}`), 0o600)
	if s, err := yuiSecret(); err != nil || s != "abcdefghijklmnopq" {
		t.Fatalf("ファイルから読めない: %q %v", s, err)
	}
	// ★echo は Windows では実行ファイルでなくシェルの組み込みなので使わない。テストのバイナリ自身を呼ぶ（TestMain の helper）
	t.Setenv(testHelperEnv, "echo")
	cmdj, _ := json.Marshal([]string{os.Args[0], "zyxwvutsrqponmlkj"})
	os.WriteFile(filepath.Join(dir, globalFile), []byte(`{"結":{"アドレス":"x","合言葉コマンド":`+string(cmdj)+`}}`), 0o600)
	if s, err := yuiSecret(); err != nil || s != "zyxwvutsrqponmlkj" {
		t.Fatalf("コマンドから読めない: %q %v", s, err)
	}
	os.WriteFile(filepath.Join(dir, globalFile), []byte(`{"結":{"アドレス":"x"}}`), 0o600)
	if s, err := yuiSecret(); s != "" || err != nil {
		t.Fatalf("出どころが無いのに合言葉を作った、または誤りにした: %q %v", s, err)
	}
	// 壊れた紡.json は「合言葉が無い」ではなく誤りとして返す（対照）
	os.WriteFile(filepath.Join(dir, globalFile), []byte(`{"結":{"アドレス":`), 0o600)
	if _, err := yuiSecret(); err == nil {
		t.Fatal("壊れた紡.json を「合言葉なし」として飲んだ")
	}
}

func TestDedupPath(t *testing.T) {
	sep := string(os.PathListSeparator)
	if got := dedupPath(strings.Join([]string{"/a", "/b", "/a", "", "/c", "/b"}, sep)); got != strings.Join([]string{"/a", "/b", "/c"}, sep) {
		t.Fatalf("二重を消さない: %q", got)
	}
}

func TestYuiRejectsFlags(t *testing.T) {
	if err := cmdYui([]string{"--read", "一覧 (決定:)"}); err == nil || !strings.Contains(err.Error(), "知らない旗") {
		t.Fatalf("旗を断らない: %v", err)
	}
}

func TestYuiLayers(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("TSUMUGI_HOME", dir)
	t.Setenv("TSUMUGI_YUI", "")
	os.WriteFile(filepath.Join(dir, globalFile), []byte(`{"結":{"アドレス":"127.0.0.1:7952"},"結の層":{"useai":{"アドレス":"127.0.0.1:7953"},"reatex":{"アドレス":"127.0.0.1:7954"},"yumeyume":{"アドレス":"127.0.0.1:7955"}}}`), 0o600)
	writeAff(t, dir, "reatex", `{"表示名":"r","セッション":[{"名前":"s","作業フォルダ":"/tmp"}],"結":{"既定":"reatex","使える":["個人","useai","reatex"]}}`)
	writeAff(t, dir, "useai", `{"表示名":"u","セッション":[{"名前":"u","作業フォルダ":"/tmp"}],"結":{"既定":"useai","使える":["個人","useai","reatex","yumeyume"]}}`)
	writeAff(t, dir, "old", `{"表示名":"o","セッション":[{"名前":"o","作業フォルダ":"/tmp"}],"結":{"アドレス":"10.0.0.1:2"}}`)
	writeAff(t, dir, "none", `{"表示名":"n","セッション":[{"名前":"n","作業フォルダ":"/tmp"}]}`)

	t.Setenv("TSUMUGI_AFFILIATION", "reatex")
	if c, l, def, err := yuiTarget(""); err != nil || c.Addr != "127.0.0.1:7954" || l != "reatex" || !def {
		t.Fatalf("既定の層に行かない: %v %s %v %v", c, l, def, err)
	}
	// 対照: 同じ所属で、使える層は通り、使えない層は断る（何でも断る実装と区別する）
	if c, _, def, err := yuiTarget("useai"); err != nil || c.Addr != "127.0.0.1:7953" || def {
		t.Fatalf("使える層（useai）が通らない: %v %v", c, err)
	}
	if _, _, _, err := yuiTarget("yumeyume"); err == nil || !strings.Contains(err.Error(), "使える層: 個人 / useai / reatex") {
		t.Fatalf("使えない層（yumeyume）を断らない、または通る道を書かない: %v", err)
	}
	if c, _, _, err := yuiTarget(personalLayer); err != nil || c.Addr != "127.0.0.1:7952" {
		t.Fatalf("--共有（個人）が「結」に行かない: %v %v", c, err)
	}
	t.Setenv("TSUMUGI_AFFILIATION", "useai")
	if _, _, _, err := yuiTarget("yumeyume"); err != nil {
		t.Fatalf("useai はゆめゆめも使えるはず: %v", err)
	}
	t.Setenv("TSUMUGI_AFFILIATION", "old")
	if c, l, _, err := yuiTarget(""); err != nil || c.Addr != "10.0.0.1:2" || l != "old" {
		t.Fatalf("旧い形（所属の結を直接書く）が動かない: %v %s %v", c, l, err)
	}
	t.Setenv("TSUMUGI_AFFILIATION", "none")
	if c, l, _, err := yuiTarget(""); err != nil || c.Addr != "127.0.0.1:7952" || l != personalLayer {
		t.Fatalf("結の決まりが無い所属が個人に戻らない: %v %s %v", c, l, err)
	}
	if _, _, _, err := yuiTarget("無い層"); err == nil || !strings.Contains(err.Error(), "このマシンの層") {
		t.Fatalf("無い層で、ある層を知らせない: %v", err)
	}
	if !writes([]string{"一覧 (決定:)\n作る (決定:x)"}) || writes([]string{"一覧 (決定:)"}) {
		t.Fatal("書き込みの見分けが違う")
	}
}
