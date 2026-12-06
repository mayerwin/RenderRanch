package main

import (
	"embed"
	"fmt"
	"io"
	"os"
	"path/filepath"
)

//go:embed internal/blenderpy/*.py
var blenderScripts embed.FS

// writeScripts puts the Blender helper scripts in the data folder and returns it.
func writeScripts(p *Paths) (string, error) {
	dir := filepath.Join(p.Root, "scripts")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	entries, err := blenderScripts.ReadDir("internal/blenderpy")
	if err != nil {
		return "", err
	}
	for _, e := range entries {
		b, err := blenderScripts.ReadFile("internal/blenderpy/" + e.Name())
		if err != nil {
			return "", err
		}
		if err := os.WriteFile(filepath.Join(dir, e.Name()), b, 0o644); err != nil {
			return "", err
		}
	}
	return dir, nil
}

// installTaskRunner copies this executable to <data>/bin/rr-task so that
// Flamenco Worker finds it on its PATH whatever the app file is called.
func installTaskRunner(p *Paths) error {
	self, err := os.Executable()
	if err != nil {
		return err
	}
	dst := filepath.Join(p.Bin, exeName("rr-task"))
	// Same content = nothing to do. Size and date are not enough: two builds
	// can have the same size, and copy or sync tools keep old dates.
	selfSum, err := sha256File(self)
	if err != nil {
		return err
	}
	if dstSum, err := sha256File(dst); err == nil && dstSum == selfSum {
		return nil
	}
	in, err := os.Open(self)
	if err != nil {
		return err
	}
	defer in.Close()
	tmp := dst + ".new"
	out, err := os.OpenFile(tmp, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o755)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		return err
	}
	out.Close()
	if err := os.Remove(dst); err != nil && !os.IsNotExist(err) {
		// Windows: an old copy is still running a task. Move it aside instead.
		old := dst + ".old-" + randomID(3)
		if err := os.Rename(dst, old); err != nil {
			os.Remove(tmp)
			return fmt.Errorf("an older task runner is in use (%s); close the app on this computer and start it again", err)
		}
	}
	if err := os.Rename(tmp, dst); err != nil {
		os.Remove(tmp)
		return err
	}
	// Leftovers from earlier runs, once nothing uses them.
	if olds, _ := filepath.Glob(filepath.Join(p.Bin, exeName("rr-task")+".old-*")); olds != nil {
		for _, o := range olds {
			os.Remove(o)
		}
	}
	return nil
}
