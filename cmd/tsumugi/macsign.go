package main

// macOS: 紡の実行ファイルに決まった識別子で署名する。
//
// ★macOS の「ローカルネットワーク」の許可は、実行ファイルの署名に付く。Go が作る実行ファイルは
// linker の ad-hoc 署名で識別子が a.out なので、確認の画面が出ず、設定の一覧にも出ない＝許可できない。
// そのまま LAN の結へつなぐと connect: no route to host（EHOSTUNREACH）になる（2026-11-28 yumeyume-main が Mac mini で実測）。
//
// ★ad-hoc（codesign -s -）で署名すると、許可が見る designated requirement が cdhash（中身のハッシュ）になる。
// 中身が変わるたびに macOS からは別のアプリに見え、自己更新のたびに許可が消えて聞き直される。
// 決まった鍵（自分で作った証明書でよい・信頼の設定が無くても codesign は通る）で署名すると、DR は
// identifier "io.github.kentakusu.tsumugi" and certificate leaf = H"…" になり、中身が変わっても同じになる
// （2026-12-05 yumeyume-main が Mac mini で実測。紡の開発側（Windows）では確かめていない）。
// 紡は、ログインのキーチェーンに macSignIdentity の名前の鍵があればそれで署名し、無ければ ad-hoc のまま署名する。
// ★それでも launchd から流す紡は no route to host のままだった（同日 yumeyume-main の実測・付属の /usr/bin/nc だけ通った）。
// 確実なのは、launchd のソケットの口で 127.0.0.1 を LAN の結へ中継し、紡は 127.0.0.1 へつなぐ形（README の macOS の節）。

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"syscall"
	"time"
)

const macSignID = "io.github.kentakusu.tsumugi"

// 署名に使う鍵の名前（キーチェーンの証明書の名前）。TSUMUGI_MAC_SIGN_IDENTITY で替えられる。
const macSignIdentityDefault = "tsumugi-local-sign"

func macSignIdentity() string {
	if v := strings.TrimSpace(os.Getenv("TSUMUGI_MAC_SIGN_IDENTITY")); v != "" {
		return v
	}
	return macSignIdentityDefault
}

// security find-identity -p codesigning の出力に、その名前の鍵があるか。
// ★-v（有効なものだけ）は付けない。自分で作った証明書は CSSMERR_TP_NOT_TRUSTED と出て -v では外れるが、codesign には使える。
func hasSignIdentity(findOutput, name string) bool {
	for _, line := range strings.Split(findOutput, "\n") {
		if strings.Contains(line, `"`+name+`"`) {
			return true
		}
	}
	return false
}

// 署名のコマンド。keyed なら鍵で、そうでなければ ad-hoc（-s -）で。
func macSignArgs(path, identity string, keyed bool) []string {
	s := "-"
	if keyed {
		s = identity
	}
	return []string{"codesign", "-f", "-s", s, "--identifier", macSignID, path}
}

// キーチェーンに鍵があるか。テストで差し替える。
var findSignIdentity = func(name string) bool {
	out, err := exec.Command("security", "find-identity", "-p", "codesigning").Output()
	return err == nil && hasSignIdentity(string(out), name)
}

// 鍵での署名が待たされたら（キーチェーンの許可の画面など）、この時間で諦めて ad-hoc にする。
var macSignTimeout = 60 * time.Second

// path を macOS の決まった識別子で署名する。macOS 以外では何もしない。テストで差し替える。
var signForMac = func(path string) error { return signForMacTo(os.Stderr, path) }

func signForMacTo(w io.Writer, path string) error {
	if runtime.GOOS != "darwin" {
		return nil
	}
	id := macSignIdentity()
	if findSignIdentity(id) {
		ctx, cancel := context.WithTimeout(context.Background(), macSignTimeout)
		args := macSignArgs(path, id, true)
		out, err := exec.CommandContext(ctx, args[0], args[1:]...).CombinedOutput()
		cancel()
		if err == nil {
			return nil
		}
		// ★鍵で署名できないときは ad-hoc で続ける（更新を止めない）。そのかわり許可は消えるので、そう書く
		fmt.Fprintf(w, "★鍵「%s」で署名できなかったので ad-hoc で署名します（ローカルネットワークの許可を聞き直されます）: %v: %s\n", id, err, strings.TrimSpace(string(out)))
	} else {
		fmt.Fprintf(w, "★キーチェーンに署名の鍵「%s」が無いので ad-hoc で署名します。更新のたびにローカルネットワークの許可を聞き直されます（README の macOS の節）\n", id)
	}
	args := macSignArgs(path, id, false)
	out, err := exec.Command(args[0], args[1:]...).CombinedOutput()
	if err != nil {
		return fmt.Errorf("codesign が失敗しました: %v: %s", err, out)
	}
	return nil
}

// LAN へつなげなかったときに、macOS のローカルネットワークの許可が無い見込みなら、直し方を返す。
func macLocalNetworkHint(goos string, err error) string {
	if goos != "darwin" || !errors.Is(err, syscall.EHOSTUNREACH) {
		return ""
	}
	return "\n★macOS で no route to host なら、「ローカルネットワーク」の許可が無い見込みです。" +
		"確実なのは、launchd のソケットの口（127.0.0.1 で受けて /usr/bin/nc で LAN の結へ渡す）を置き、紡.json の結の宛先を 127.0.0.1 にすることです（許可が要らない・README の macOS の節）。" +
		"直接つなぐなら、" +
		"紡の実行ファイルの署名の識別子が " + macSignID + " か確かめ（codesign -dv ~/.local/bin/tsumugi）、" +
		"違えば tsumugi install をやり直して署名し直してください（鍵「" + macSignIdentity() + "」があればそれで、無ければ ad-hoc で署名します）。" +
		"一度も許可していなければ、システム設定 → プライバシーとセキュリティ → ローカルネットワーク で許可します（README の macOS の節）"
}

// tsumugi install で打つ署名のコマンド。鍵があればその鍵で、無ければ ad-hoc で（そのときは知らせる）。
func macInstallSignArgs(path string) []string {
	id := macSignIdentity()
	if findSignIdentity(id) {
		return macSignArgs(path, id, true)
	}
	fmt.Fprintf(os.Stderr, "★キーチェーンに署名の鍵「%s」が無いので ad-hoc で署名します。更新のたびにローカルネットワークの許可を聞き直されます（README の macOS の節）\n", id)
	return macSignArgs(path, id, false)
}
