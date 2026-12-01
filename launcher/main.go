// CARE Anywhere launcher: starts CARE's services from the bundle folder, keeps their data in
// a per-user data folder, and shows their status on a local dashboard.
package main

import (
	"flag"
	"fmt"
	"io"
	"log"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"syscall"
)

func main() {
	root := flag.String("root", defaultRoot(), "bundle folder (holds python/, postgres/ and app/)")
	data := flag.String("data", defaultDataDir(), "data folder (database, files, logs, keys)")
	// Below 32768: Linux hands out 32768-60999 for outgoing connections, which can take a port.
	port := flag.Int("port", 27100, "CARE's web port; the dashboard uses port-1 and services port+1 to port+4")
	headless := flag.Bool("headless", false, "no window: serve the dashboard at http://127.0.0.1:<port-1> only")
	flag.Parse()

	if err := os.MkdirAll(filepath.Join(*data, "logs"), 0o700); err != nil {
		log.Fatal(err)
	}
	if f, err := os.OpenFile(filepath.Join(*data, "logs", "launcher.log"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600); err == nil {
		// File first: a windowed Windows program has no usable stderr.
		log.SetOutput(io.MultiWriter(f, os.Stderr))
	}

	l, err := newLauncher(*root, *data, *port)
	if err != nil {
		log.Fatal(err)
	}
	dashboard, err := l.serveDashboard()
	if err != nil {
		// Most likely CARE Anywhere is already running: show its dashboard instead.
		log.Printf("dashboard: %v", err)
		openBrowser(fmt.Sprintf("http://127.0.0.1:%d", *port-1))
		os.Exit(1)
	}
	log.Printf("CARE Anywhere dashboard: %s", dashboard)
	log.Printf("data folder: %s", *data)

	signals := make(chan os.Signal, 1)
	signal.Notify(signals, os.Interrupt, syscall.SIGTERM)
	go l.startAll()
	if *headless {
		select {
		case <-signals:
		case <-l.quit:
		}
	} else {
		// Blocks until the window is closed, the dashboard's Stop button is used, or a signal arrives.
		runWindow(dashboard, l.quit, signals)
	}
	log.Print("stopping CARE Anywhere")
	l.stopAll()
}

// defaultRoot is the folder next to the launcher, or Contents/Resources inside a macOS app.
func defaultRoot() string {
	dir := exeDir()
	if res := filepath.Join(dir, "..", "Resources"); filepath.Base(dir) == "MacOS" {
		if _, err := os.Stat(filepath.Join(res, "app")); err == nil {
			return filepath.Clean(res)
		}
	}
	return dir
}

func exeDir() string {
	exe, err := os.Executable()
	if err != nil {
		return "."
	}
	if resolved, err := filepath.EvalSymlinks(exe); err == nil {
		exe = resolved
	}
	return filepath.Dir(exe)
}

func defaultDataDir() string {
	home, _ := os.UserHomeDir()
	switch runtime.GOOS {
	case "windows":
		if dir := os.Getenv("LOCALAPPDATA"); dir != "" {
			return filepath.Join(dir, "CARE Anywhere")
		}
	case "darwin":
		return filepath.Join(home, "Library", "Application Support", "CARE Anywhere")
	}
	if dir := os.Getenv("XDG_DATA_HOME"); dir != "" {
		return filepath.Join(dir, "care-anywhere")
	}
	return filepath.Join(home, ".local", "share", "care-anywhere")
}

func openBrowser(url string) {
	var cmd *exec.Cmd
	switch runtime.GOOS {
	case "windows":
		cmd = exec.Command("rundll32", "url.dll,FileProtocolHandler", url)
	case "darwin":
		cmd = exec.Command("open", url)
	default:
		cmd = exec.Command("xdg-open", url)
	}
	if err := cmd.Start(); err != nil {
		fmt.Fprintf(os.Stderr, "open %s in your browser\n", url)
	}
}
