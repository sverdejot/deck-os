package main

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"text/template"
)

const label = "com.deck-os.deckd"

var plist = template.Must(template.New("plist").Parse(`<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0"><dict>
  <key>Label</key><string>{{.Label}}</string>
  <key>ProgramArguments</key><array>
    <string>{{.Exe}}</string><string>run</string>
    <string>-config</string><string>{{.Config}}</string><string>-data</string><string>{{.Data}}</string>
  </array>
  <key>RunAtLoad</key><true/>
  <key>KeepAlive</key><true/>
  <key>StandardErrorPath</key><string>{{.Data}}/log/deckd.log</string>
</dict></plist>
`))

func plistPath() string { return home("Library", "LaunchAgents", label+".plist") }

func domain() string { return fmt.Sprintf("gui/%d", os.Getuid()) }

func install(config, data string) error {
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	if exe, err = filepath.EvalSymlinks(exe); err != nil {
		return err
	}
	if strings.ContainsAny(exe+config+data, "<>&") {
		return fmt.Errorf("a path has characters a plist can't hold")
	}
	for _, d := range []string{filepath.Join(data, "log"), filepath.Join(config, "apps")} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			return err
		}
	}
	if err := installBundle(filepath.Dir(exe), config); err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(plistPath()), 0o755); err != nil {
		return err
	}
	f, err := os.Create(plistPath())
	if err != nil {
		return err
	}
	err = plist.Execute(f, map[string]string{"Label": label, "Exe": exe, "Config": config, "Data": data})
	if err := f.Close(); err != nil {
		return err
	}
	if err != nil {
		return err
	}
	_ = exec.Command("launchctl", "bootout", domain()+"/"+label).Run()
	return exec.Command("launchctl", "bootstrap", domain(), plistPath()).Run()
}

func uninstall() error {
	_ = exec.Command("launchctl", "bootout", domain()+"/"+label).Run()
	return os.Remove(plistPath())
}

// installBundle copies the apps that come next to deckd (a release has them) over the ones of the
// same name, and the example configuration where there is none. Other apps are left alone.
func installBundle(from, config string) error {
	apps, err := os.ReadDir(filepath.Join(from, "apps"))
	if err != nil && !os.IsNotExist(err) {
		return err
	}
	for _, a := range apps {
		if !a.IsDir() {
			continue
		}
		src, dst := filepath.Join(from, "apps", a.Name()), filepath.Join(config, "apps", a.Name())
		if src == dst {
			continue
		}
		files, err := os.ReadDir(src)
		if err != nil {
			return err
		}
		if err := os.MkdirAll(dst, 0o755); err != nil {
			return err
		}
		for _, f := range files {
			if err := copyFile(filepath.Join(src, f.Name()), filepath.Join(dst, f.Name())); err != nil {
				return err
			}
		}
	}
	for _, n := range []string{"deckd.toml", "macro-pad.toml"} {
		dst := filepath.Join(config, n)
		if _, err := os.Stat(dst); err == nil {
			continue
		}
		if err := copyFile(filepath.Join(from, "examples", n), dst); err != nil && !os.IsNotExist(err) {
			return err
		}
	}
	return nil
}

// copyFile replaces dst in one step: macOS kills a running program whose file changes under it.
func copyFile(src, dst string) error {
	st, err := os.Stat(src)
	if err != nil {
		return err
	}
	b, err := os.ReadFile(src)
	if err != nil {
		return err
	}
	tmp := dst + ".new"
	if err := os.WriteFile(tmp, b, st.Mode().Perm()); err != nil {
		return err
	}
	return os.Rename(tmp, dst)
}
