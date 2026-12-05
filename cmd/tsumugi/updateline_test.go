package main

import (
	"strings"
	"testing"
)

// 「更新」の欄が無い機は、自動では更新しないことが status に出る（黙って止まらない）
func TestUpdateStatusLine(t *testing.T) {
	none := updateStatusLine(globalConfig{}, homeState{})
	if !strings.Contains(none, "自動では更新しません") || !strings.Contains(none, "記録なし") {
		t.Fatalf("欄が無いのに、止まっていると読めない: %q", none)
	}
	empty := updateStatusLine(globalConfig{Update: &updateSpec{}}, homeState{})
	if !strings.Contains(empty, "自動では更新しません") {
		t.Fatalf("「いつ」が空なのに、止まっていると読めない: %q", empty)
	}
	on := updateStatusLine(globalConfig{Update: &updateSpec{Cron: "30 4 * * *"}}, homeState{LastUpdate: "2026-12-05T04:30:00+09:00"})
	if strings.Contains(on, "自動では更新しません") || !strings.Contains(on, "30 4 * * *") || !strings.Contains(on, "の回") {
		t.Fatalf("設定がある機の行がおかしい: %q", on)
	}
}
