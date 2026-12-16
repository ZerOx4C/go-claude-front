// Package window はアプリの画面を、ブラウザではなく専用のウィンドウで開く。Windows だけで使える。
package window

// Options はウィンドウの設定。
type Options struct {
	Title string
	URL   string
	// DataPath は WebView2 がキャッシュなどを置くフォルダの絶対パス。
	DataPath string
	// ConfirmClose は利用者がウィンドウを閉じようとしたときに呼ぶ。
	// 空でない文を返すと、その文で確認を出し、「はい」のときだけ閉じる。
	ConfirmClose func() string
}
