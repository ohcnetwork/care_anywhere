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
	root := flag.String("root", exeDir(), "bundle folder (holds python/, postgres/ and app/)")
	data := flag.String("data", defaultDataDir(), "data folder (database, files, logs, keys)")
	port := flag.Int("port", 47100, "CARE's web port; the dashboard uses port-1 and services port+1 to port+4")
	noBrowser := flag.Bool("no-browser", false, "don't open the dashboard in a browser")
	flag.Parse()

	if err := os.MkdirAll(filepath.Join(*data, "logs"), 0o700); err != nil {
		log.Fatal(err)
	}
	if f, err := os.OpenFile(filepath.Join(*data, "logs", "launcher.log"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600); err == nil {
		log.SetOutput(io.MultiWriter(os.Stderr, f))
	}

	l, err := newLauncher(*root, *data, *port)
	if err != nil {
		log.Fatal(err)
	}
	dashboard, err := l.serveDashboard()
	if err != nil {
		log.Fatalf("dashboard: %v (is CARE Anywhere already running?)", err)
	}
	log.Printf("CARE Anywhere dashboard: %s", dashboard)
	log.Printf("data folder: %s", *data)
	if !*noBrowser {
		openBrowser(dashboard)
	}

	signals := make(chan os.Signal, 1)
	signal.Notify(signals, os.Interrupt, syscall.SIGTERM)
	go l.startAll()
	select {
	case <-signals:
	case <-l.quit:
	}
	log.Print("stopping CARE Anywhere")
	l.stopAll()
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
