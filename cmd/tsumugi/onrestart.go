package main

import (
	"fmt"
	"io"
	"strings"
	"time"
)

// 起き直したら: セッションのプロセスが入れ替わったら（OS の再起動・Claude Code の更新・落ちた・紡の起こし直し、
// だれが起こし直したかによらず）、所属.json の「起き直したら」の指示を、そのセッションへの届けとして積む。
// 積んだ届けは、次の run（deliverQueue）が渡す。
//
// 入れ替わりは claude agents の startedAt（プロセスが起きた時刻）で見る。控えに前の時刻が無いとき
// （初めて見る・この版に上げた直後）は控えるだけで積まない。最初の起動は「最初の指示」が受け持つ。
// ★Claude Code の自動更新でも背景のセッションは起き直すので、更新のたびにこの指示が届く。指示は軽く書く。
// ★見ていないもの: run が回ってこないあいだの入れ替わりは、次の run で 1 回にまとまる（何回起き直したかは数えない）。

const restartMark = "【起き直し】"

// 控えの prev に、いま動いている a の起きた時刻を写す。入れ替わっていて「起き直したら」があれば届けに積む。
// 積めなかったときは時刻を写さない（次の run でもう一度積みに行く）。
func noteRestart(w io.Writer, af affiliation, s sessionSpec, prev *sessionState, a agent, now time.Time) {
	before := prev.StartedAt
	if a.StartedAt == 0 || a.StartedAt == before {
		return
	}
	if before == 0 || s.OnRestart == "" {
		prev.StartedAt = a.StartedAt
		return
	}
	// まだ渡していない起き直しが溜まっていれば、重ねて積まない（同じ点呼を 2 回させない）
	qs, err := loadQueue(af)
	if err != nil {
		fmt.Fprintf(w, "★%s/%s: 起き直しました（%s）が、届け待ちを読めないので「起き直したら」を積みません（次の回にもう一度）: %v\n",
			af.ID, s.Name, msTime(a.StartedAt), err)
		return
	}
	for _, q := range qs {
		if q.Name == s.Name && strings.HasPrefix(q.Prompt, restartMark) {
			prev.StartedAt = a.StartedAt
			fmt.Fprintf(w, "%s/%s: 起き直しました（%s）。「起き直したら」はまだ渡していないものが届け待ちにあるので、重ねません\n",
				af.ID, s.Name, msTime(a.StartedAt))
			return
		}
	}
	prompt := fmt.Sprintf("%s%s に起き直しました（前は %s に起きていた）。%s", restartMark, msTime(a.StartedAt), msTime(before), s.OnRestart)
	if _, err := enqueue(af, s.Name, prompt, now); err != nil {
		fmt.Fprintf(w, "★%s/%s: 起き直しました（%s）が、「起き直したら」を届けに積めませんでした（次の回にもう一度）: %v\n",
			af.ID, s.Name, msTime(a.StartedAt), err)
		return
	}
	prev.StartedAt = a.StartedAt
	fmt.Fprintf(w, "%s/%s: 起き直しました（%s）。「起き直したら」を届けに積みました（次の回に渡す）\n", af.ID, s.Name, msTime(a.StartedAt))
}

func msTime(ms int64) string { return time.UnixMilli(ms).Format("2006-01-02 15:04:05") }
