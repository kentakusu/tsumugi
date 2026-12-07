package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// 「チャネル」が true でも、管理設定に許可が無ければチャネルを使わない（黙って届けが消えるのを防ぐ）
func TestChannelNeedsPolicy(t *testing.T) {
	home := t.TempDir()
	t.Setenv("TSUMUGI_HOME", home)
	if err := os.WriteFile(filepath.Join(home, globalFile), []byte(`{"チャネル": true}`), 0o600); err != nil {
		t.Fatal(err)
	}
	pol := filepath.Join(t.TempDir(), "tsumugi.json")
	saved := channelPolicyPaths
	t.Cleanup(func() { channelPolicyPaths = saved })
	channelPolicyPaths = func() []string { return []string{pol} }

	// 許可が無い
	if channelOn() {
		t.Fatal("管理設定に許可が無いのにチャネルを使う")
	}
	if w := channelPolicyWarning(); !strings.Contains(w, "許可がありません") {
		t.Fatalf("許可が無いのに知らせが出ない: %q", w)
	}
	// 許可がある
	if err := os.WriteFile(pol, []byte(channelPolicy), 0o600); err != nil {
		t.Fatal(err)
	}
	if !channelOn() {
		t.Fatal("許可があるのにチャネルを使わない")
	}
	if w := channelPolicyWarning(); w != "" {
		t.Fatalf("許可があるのに知らせが出る: %q", w)
	}
	// 紡.json で切っているときは、許可が無くても知らせない
	if err := os.WriteFile(filepath.Join(home, globalFile), []byte(`{"チャネル": false}`), 0o600); err != nil {
		t.Fatal(err)
	}
	os.Remove(pol)
	if channelOn() || channelPolicyWarning() != "" {
		t.Fatal("チャネルを切っているのに使う・知らせる")
	}
}
