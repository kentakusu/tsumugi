package main

import (
	"strings"
	"testing"
)

// security find-identity -p codesigning の出力から鍵を見つける。自分で作った証明書は
// CSSMERR_TP_NOT_TRUSTED が付いても使えるので、見つけたことにする。名前が部分一致だけのものは見つけない（対照）。
func TestHasSignIdentity(t *testing.T) {
	out := "\nPolicy: Code Signing\n  Matching identities\n" +
		`  1) 431EA3E0AAAABBBBCCCCDDDDEEEEFFFF00001111 "tsumugi-local-sign" (CSSMERR_TP_NOT_TRUSTED)` + "\n" +
		"     1 identities found\n\n  Valid identities only\n     0 valid identities found\n"
	if !hasSignIdentity(out, "tsumugi-local-sign") {
		t.Fatal("信頼の設定が無い自分の鍵を見つけない")
	}
	if hasSignIdentity(out, "tsumugi-local") || hasSignIdentity(out, "other") {
		t.Fatal("名前の違う鍵を見つけた")
	}
	if hasSignIdentity("     0 identities found\n", "tsumugi-local-sign") {
		t.Fatal("鍵の無い出力で見つけた")
	}
}

// 鍵があればその鍵で、無ければ ad-hoc（-s -）で、どちらも決まった識別子で署名する。
func TestMacSignArgs(t *testing.T) {
	if got := strings.Join(macSignArgs("/p/tsumugi", "tsumugi-local-sign", true), " "); got != "codesign -f -s tsumugi-local-sign --identifier "+macSignID+" /p/tsumugi" {
		t.Fatalf("鍵での署名のコマンドが違う: %s", got)
	}
	if got := strings.Join(macSignArgs("/p/tsumugi", "tsumugi-local-sign", false), " "); got != "codesign -f -s - --identifier "+macSignID+" /p/tsumugi" {
		t.Fatalf("ad-hoc の署名のコマンドが違う: %s", got)
	}
}

// 鍵の名前は既定 tsumugi-local-sign、TSUMUGI_MAC_SIGN_IDENTITY で替えられる。
// install の署名は、キーチェーンに鍵があるときだけ鍵で（無ければ ad-hoc・対照）。
func TestMacInstallSignArgs(t *testing.T) {
	old := findSignIdentity
	t.Cleanup(func() { findSignIdentity = old })
	var asked string
	findSignIdentity = func(name string) bool { asked = name; return true }
	t.Setenv("TSUMUGI_MAC_SIGN_IDENTITY", "")
	if a := macInstallSignArgs("/x"); a[3] != "tsumugi-local-sign" || asked != "tsumugi-local-sign" {
		t.Fatalf("既定の鍵で署名しない: %q（探した名前 %q）", a, asked)
	}
	t.Setenv("TSUMUGI_MAC_SIGN_IDENTITY", "my-key")
	if a := macInstallSignArgs("/x"); a[3] != "my-key" || asked != "my-key" {
		t.Fatalf("環境変数の鍵で署名しない: %q（探した名前 %q）", a, asked)
	}
	findSignIdentity = func(string) bool { return false }
	if a := macInstallSignArgs("/x"); a[3] != "-" {
		t.Fatalf("鍵が無いのに ad-hoc にしない: %q", a)
	}
}
