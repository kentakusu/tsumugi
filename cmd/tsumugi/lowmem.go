package main

import (
	"bufio"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// 空きメモリが足りずに Claude Code が片付けたセッションは、片付けからこの時間は起こし直さない。
// ★Claude Code は空きメモリが少ないと、空いている背景セッションを片付ける（daemon.log の
// 「bg retire <ID の頭 8 桁>: settled, idle 5m [low memory]」）。紡がすぐ起こし直すと、メモリが戻らないまま
// 「片付ける → 起こし直す」を 5 分おきに繰り返す（2026-12-04 10 時〜12-05 05 時 JST・Windows で 348 行。
// 起こしたセッションがまたメモリを使うので、空きは最小 162MB まで落ちた）。
// 届け・定時はこの間も止めずに渡す（deliverQueue・deliverSchedules は、ここより前に止まっているものを起こす）。
var lowMemHold = 30 * time.Minute

// daemon.log の「[low memory]」の退役を、ID の頭 8 桁ごとに最後の時刻で返す。テストで差し替える。
var lowMemRetired = readLowMemRetired

func readLowMemRetired() map[string]time.Time {
	home, err := claudeHome()
	if err != nil {
		return nil
	}
	f, err := os.Open(filepath.Join(home, "daemon.log"))
	if err != nil {
		return nil
	}
	defer f.Close()
	return parseLowMemRetired(f)
}

func parseLowMemRetired(f *os.File) map[string]time.Time {
	// 末尾だけ読む（daemon.log は伸び続ける。lowMemHold より古い行は要らない）
	if fi, err := f.Stat(); err == nil && fi.Size() > 256*1024 {
		f.Seek(fi.Size()-256*1024, io.SeekStart)
	}
	out := map[string]time.Time{}
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 64*1024), 1024*1024)
	for sc.Scan() {
		line := sc.Text()
		if !strings.HasPrefix(line, "[") || !strings.Contains(line, "[low memory]") {
			continue
		}
		i := strings.Index(line, "bg retire ")
		end := strings.Index(line, "]")
		if i < 0 || end < 2 {
			continue
		}
		t, err := time.Parse(time.RFC3339Nano, line[1:end])
		if err != nil {
			continue
		}
		id := line[i+len("bg retire "):]
		if j := strings.Index(id, ":"); j > 0 {
			id = id[:j]
		} else {
			continue
		}
		if t.After(out[id]) {
			out[id] = t
		}
	}
	return out
}

// 「起こし直す」のうち、空きメモリが足りずに片付けられた直後のものを、この回は外す。
// 外したことは必ず書く（黙って起こさないと、止まっているのか待っているのか分からない）。
func holdLowMemory(w io.Writer, acts []action, states map[string]affState, now time.Time) ([]action, int) {
	var retired map[string]time.Time
	var out []action
	held := 0
	for _, a := range acts {
		if a.Verb != "起こし直す" || a.Cloud {
			out = append(out, a)
			continue
		}
		id := states[a.Affiliation].Sessions[a.Name].SessionID
		if len(id) < 8 {
			out = append(out, a)
			continue
		}
		if retired == nil {
			if retired = lowMemRetired(); retired == nil {
				retired = map[string]time.Time{}
			}
		}
		t, ok := retired[id[:8]]
		if left := t.Add(lowMemHold).Sub(now); ok && left > 0 {
			fmt.Fprintf(w, "%s/%s: 空きメモリが足りずに Claude Code が片付けた（%s）ので、起こし直しは控える（あと %d 分。届け・定時は渡す）\n",
				a.Affiliation, a.Name, t.Local().Format("15:04"), int(left.Minutes())+1)
			held++
			continue
		}
		out = append(out, a)
	}
	return out, held
}
