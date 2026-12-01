package main

import (
	"os"
	"runtime"

	webview "github.com/webview/webview_go"
)

// The window must be created and run on the main OS thread.
func init() { runtime.LockOSThread() }

// runWindow shows the dashboard in a native window (WebKit on macOS, WebView2 on Windows,
// WebKitGTK on Linux) until it is closed or CARE is stopped another way.
func runWindow(url string, quit <-chan struct{}, signals <-chan os.Signal) {
	w := webview.New(false)
	defer w.Destroy()
	w.SetTitle("CARE Anywhere")
	w.SetSize(1000, 780, webview.HintNone)
	// Links meant for the user's browser (Open CARE) go through this instead of the window.
	_ = w.Bind("openExternal", func(u string) { openBrowser(u) })
	go func() {
		select {
		case <-quit:
		case <-signals:
		}
		w.Dispatch(w.Terminate)
	}()
	w.Navigate(url)
	w.Run()
}
