package window

import (
	"context"
	"errors"
	"sync/atomic"
	"unsafe"

	webview2 "github.com/jchv/go-webview2"
	"golang.org/x/sys/windows"
)

// Supported はウィンドウを開ける環境なら true。
const Supported = true

var (
	user32               = windows.NewLazySystemDLL("user32.dll")
	getModuleHandle      = windows.NewLazySystemDLL("kernel32.dll").NewProc("GetModuleHandleW")
	callWindowProc       = user32.NewProc("CallWindowProcW")
	findWindow           = user32.NewProc("FindWindowExW")
	getDpiForSystem      = user32.NewProc("GetDpiForSystem")
	getDpiForWindow      = user32.NewProc("GetDpiForWindow")
	getSystemMetrics     = user32.NewProc("GetSystemMetrics")
	isIconic             = user32.NewProc("IsIconic")
	loadImage            = user32.NewProc("LoadImageW")
	sendMessage          = user32.NewProc("SendMessageW")
	setDpiAwareness      = user32.NewProc("SetProcessDpiAwarenessContext")
	setForegroundWindow  = user32.NewProc("SetForegroundWindow")
	setWindowLongPtr     = user32.NewProc("SetWindowLongPtrW")
	setWindowPos         = user32.NewProc("SetWindowPos")
	showWindow           = user32.NewProc("ShowWindow")
	className            = "webview"   // go-webview2 が使うウィンドウクラスの名前
	gwlpWndProc          = ^uintptr(3) // -4
	perMonitorAwareV2    = ^uintptr(3) // -4
	errWebViewNotStarted = errors.New("WebView2 を始められませんでした。Microsoft Edge WebView2 ランタイムが入っているか確かめてください")
)

const (
	wmClose      = 0x0010
	wmDpiChanged = 0x02E0
	swRestore    = 9
	swpNoZOrder  = 0x0004
	swpNoActive  = 0x0010
	wmSetIcon    = 0x0080
	iconSmall    = 0
	iconBig      = 1
	imageIcon    = 1
	lrShared     = 0x8000
	smCxSmIcon   = 49
	smCySmIcon   = 50

	// bigIcon は、拡大率100%で大きいアイコンに付ける絵の大きさ。タスクバー(24px)へは半分に、
	// Alt+Tab(32px)へは3分の2に縮めて描かれる。どちらかの大きさにすると、もう一方では引き伸ばされてぼやける。
	bigIcon = 48

	// iconID は exe に埋め込んだアイコンのID。Makefile の go-winres が、このIDで埋め込む。
	iconID = 1

	width, height       = 1200, 860
	minWidth, minHeight = 480, 400
)

type rect struct{ left, top, right, bottom int32 }

// Run はウィンドウを開き、閉じられるまで待つ。ctx が終わったら、確認を出さずに閉じる。
// main の goroutine から呼ぶ(ウィンドウは、開いたスレッドでしか操作できない)。1つのプロセスで1回だけ呼べる。
func Run(ctx context.Context, o Options) error {
	// 拡大率の設定に合わせて描く。指定しないと、100% で描いたものが引き伸ばされてぼやける。
	setDpiAwareness.Call(perMonitorAwareV2)
	scale := func(n int) int { return n }
	if getDpiForSystem.Find() == nil {
		dpi, _, _ := getDpiForSystem.Call()
		scale = func(n int) int { return n * int(dpi) / 96 }
	}

	w := webview2.NewWithOptions(webview2.WebViewOptions{
		// Debug は指定しない。指定すると、標準の右クリックメニューと開発者ツールが使えるようになる。
		DataPath:  o.DataPath,
		AutoFocus: true,
		WindowOptions: webview2.WindowOptions{
			Title: o.Title, Width: uint(scale(width)), Height: uint(scale(height)), Center: true, IconId: iconID,
		},
	})
	if w == nil {
		return errWebViewNotStarted
	}
	w.SetSize(scale(minWidth), scale(minHeight), webview2.HintMin)
	setIcons(uintptr(w.Window()))

	// go-webview2 は閉じる前に尋ねる手段も、拡大率の違う画面へ移ったときの処理も持たないので、
	// ウィンドウへの通知を先に受け取って自分で扱う。
	var quitting atomic.Bool
	var original uintptr
	proc := windows.NewCallback(func(hwnd, msg, wp, lp uintptr) uintptr {
		switch msg {
		case wmClose:
			if !quitting.Load() && o.ConfirmClose != nil {
				if text := o.ConfirmClose(); text != "" && !confirm(hwnd, o.Title, text) {
					return 0
				}
			}
		case wmDpiChanged:
			// lp は、移った先の拡大率に合う位置と大きさを指す。
			r := *(**rect)(unsafe.Pointer(&lp))
			setWindowPos.Call(hwnd, 0, uintptr(r.left), uintptr(r.top), uintptr(r.right-r.left), uintptr(r.bottom-r.top), swpNoZOrder|swpNoActive)
			return 0
		}
		r, _, _ := callWindowProc.Call(original, hwnd, msg, wp, lp)
		return r
	})
	original, _, _ = setWindowLongPtr.Call(uintptr(w.Window()), gwlpWndProc, proc)

	stop := context.AfterFunc(ctx, func() {
		quitting.Store(true)
		w.Destroy()
	})
	defer stop()

	w.Navigate(o.URL)
	w.Run()
	return nil
}

// setIcons は、ウィンドウのアイコンを、描かれる大きさの絵で付け直す。
// go-webview2 は SM_CXICON(100%で32px)の絵を1枚だけ付けるので、それより小さく描くタイトルバー(16px)と
// タスクバー(24px)では縮められてぼやける。
func setIcons(hwnd uintptr) {
	hinst, _, _ := getModuleHandle.Call(0)
	set := func(kind, cx, cy uintptr) {
		if icon, _, _ := loadImage.Call(hinst, iconID, imageIcon, cx, cy, lrShared); icon != 0 {
			sendMessage.Call(hwnd, wmSetIcon, kind, icon)
		}
	}
	cx, _, _ := getSystemMetrics.Call(smCxSmIcon)
	cy, _, _ := getSystemMetrics.Call(smCySmIcon)
	set(iconSmall, cx, cy)
	dpi := uintptr(96)
	if getDpiForWindow.Find() == nil {
		dpi, _, _ = getDpiForWindow.Call(hwnd)
	}
	size := bigIcon * dpi / 96
	set(iconBig, size, size)
}

func confirm(hwnd uintptr, title, text string) bool {
	answer, _ := windows.MessageBox(windows.HWND(hwnd), utf16(text), utf16(title), windows.MB_YESNO|windows.MB_ICONWARNING|windows.MB_DEFBUTTON2)
	return answer == 6 // IDYES
}

// Raise は、プロセス pid が開いている title のウィンドウがあれば手前に出して true を返す。
func Raise(title string, pid int) bool {
	var hwnd uintptr
	for {
		hwnd, _, _ = findWindow.Call(0, hwnd, uintptr(unsafe.Pointer(utf16(className))), uintptr(unsafe.Pointer(utf16(title))))
		if hwnd == 0 {
			return false
		}
		var owner uint32
		windows.GetWindowThreadProcessId(windows.HWND(hwnd), &owner)
		if int(owner) == pid {
			break
		}
	}
	if minimized, _, _ := isIconic.Call(hwnd); minimized != 0 {
		showWindow.Call(hwnd, swRestore)
	}
	setForegroundWindow.Call(hwnd)
	return true
}

// Alert はエラーの文 text をダイアログで知らせ、閉じられるまで待つ。
func Alert(title, text string) {
	windows.MessageBox(0, utf16(text), utf16(title), windows.MB_OK|windows.MB_ICONERROR)
}

// utf16 は s を Windows の API に渡す形にする。途中に NUL があれば、そこまでにする。
func utf16(s string) *uint16 {
	for i := range len(s) {
		if s[i] == 0 {
			s = s[:i]
			break
		}
	}
	p, _ := windows.UTF16PtrFromString(s)
	return p
}
