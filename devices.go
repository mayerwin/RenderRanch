package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

// DeviceProbe is what a computer's Blender renders and denoises on
// (devices.py): its GPU back-ends, and for each way a file can ask for
// denoising, the device Cycles really denoises on, read from Cycles' own log.
// Two computers whose answers match give the same pixels.
type DeviceProbe struct {
	Format   int               `json:"format"`   // probeFormat: older measurements are made again
	Driver   string            `json:"driver"`   // NVIDIA driver when measured (a new driver is measured again)
	Blender  string            `json:"blender"`  // the Blender it was measured with (path|size|mtime)
	Backends []string          `json:"backends"` // in the order setup_render.py picks them
	Denoise  map[string]string `json:"denoise"`  // "<render device>|<denoiser>|<0/1 use GPU>" -> "OpenImageDenoise on the CPU"...
}

const probeFormat = 2

// blenderStamp identifies a Blender executable (a new version or build
// is measured again).
func blenderStamp(blender string) string {
	fi, err := os.Stat(blender)
	if err != nil {
		return blender
	}
	return fmt.Sprintf("%s|%d|%d", blender, fi.Size(), fi.ModTime().Unix())
}

// probeDevices measures this computer once per Blender (kept in cacheFile):
// its GPU back-ends, then each denoising case in its own Blender, so a case
// that crashes Blender only loses that case (marked "failed").
func probeDevices(blender, scripts, cacheFile string) DeviceProbe {
	stamp := blenderStamp(blender)
	var p DeviceProbe
	if b, err := os.ReadFile(cacheFile); err == nil && json.Unmarshal(b, &p) == nil && p.Blender == stamp && p.Format == probeFormat && p.Driver == nvidiaDriver() && p.Denoise != nil {
		return p
	}
	run := func(arg string, debug bool) string {
		args := []string{"-b", "--factory-startup", "--python", filepath.Join(scripts, "devices.py")}
		if debug {
			args = append(args, "--debug-cycles")
		}
		// A Blender that hangs (a stuck drive, a GPU driver) never blocks the
		// app: the case counts as failed and is measured again next start.
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
		defer cancel()
		cmd := exec.CommandContext(ctx, blender, append(args, "--", arg)...)
		hideWindow(cmd)
		dieWithParent(cmd)
		out, _ := cmd.CombinedOutput()
		return string(out)
	}
	p = DeviceProbe{Format: probeFormat, Blender: stamp, Driver: nvidiaDriver(), Denoise: map[string]string{}}
	listed := false
	for _, l := range strings.Split(run("list", false), "\n") {
		if v, ok := strings.CutPrefix(strings.TrimSpace(l), "RR_BACKENDS"); ok {
			listed = true
			p.Backends = []string{}
			for _, x := range strings.Split(strings.TrimSpace(v), ",") {
				if x != "" {
					p.Backends = append(p.Backends, x)
				}
			}
		}
	}
	if !listed {
		return p // Blender did not start: measured again next time
	}
	driver := p.Driver
	devs := []string{"CPU"}
	if len(p.Backends) > 0 {
		devs = append(devs, p.Backends[0])
	}
	if contains(p.Backends, "OPTIX") && p.Backends[0] != "OPTIX" {
		devs = append(devs, "OPTIX")
	}
	for _, dev := range devs {
		for _, dn := range []string{"OPTIX", "OPENIMAGEDENOISE"} {
			for _, g := range []string{"0", "1"} {
				key := dev + "|" + dn + "|" + g
				out := run(key, true)
				label, isa := "failed", ""
				for _, l := range strings.Split(out, "\n") {
					l = strings.TrimSpace(l)
					if _, v, ok := strings.Cut(l, "Using "); ok && strings.HasSuffix(l, "CPU kernels.") {
						isa = strings.TrimSuffix(v, " CPU kernels.")
					}
					if _, v, ok := strings.Cut(l, "Denoising on:"); ok {
						label = denoiseLabel(key, strings.TrimSpace(v), isa, driver)
					}
				}
				p.Denoise[key] = label
			}
		}
	}
	b, _ := json.MarshalIndent(p, "", "  ")
	os.WriteFile(cacheFile, b, 0o644)
	return p
}

// nvidiaDriver is the NVIDIA driver version ("" without one): the OptiX
// denoiser comes with the driver, so it is part of how a computer denoises.
func nvidiaDriver() string {
	// Linux: the kernel module says it, even where nvidia-smi is not on PATH.
	if b, err := os.ReadFile("/proc/driver/nvidia/version"); err == nil {
		for _, f := range strings.Fields(string(b)) {
			if len(f) >= 5 && f[0] >= '0' && f[0] <= '9' && strings.Count(f, ".") >= 1 {
				return f
			}
		}
	}
	cmd := exec.Command("nvidia-smi", "--query-gpu=driver_version", "--format=csv,noheader")
	hideWindow(cmd)
	out, err := cmd.Output()
	if err != nil {
		return ""
	}
	v, _, _ := strings.Cut(strings.TrimSpace(string(out)), "\n")
	return strings.TrimSpace(v)
}

// denoiseLabel names a denoising device from Cycles' log line, e.g.
// "NVIDIA GeForce RTX 4070 Laptop GPU (OptiX) [CUDA_..._OptiX]", with what
// else changes its pixels: the CPU's instruction set, the NVIDIA driver.
func denoiseLabel(key, line, isa, driver string) string {
	name, id, _ := strings.Cut(line, " [")
	if strings.HasPrefix(id, "CPU") {
		if isa != "" {
			return "OpenImageDenoise on the CPU (" + isa + ")"
		}
		return "OpenImageDenoise on the CPU"
	}
	for _, suffix := range []string{" (OptiX)", " (CUDA)", " (HIP)", " (oneAPI)", " (Metal)"} {
		name = strings.TrimSuffix(name, suffix)
	}
	if driver != "" && strings.Contains(strings.ToUpper(name), "NVIDIA") {
		name += ", driver " + driver
	}
	parts := strings.Split(key, "|")
	if len(parts) == 3 && parts[1] == "OPTIX" && strings.Contains(id, "OptiX") {
		return "OptiX on " + name
	}
	return "OpenImageDenoise on " + name
}

// renderDevice: what setup_render.py renders on (the first GPU back-end,
// OptiX only with Open Shading Language, otherwise the CPU).
func renderDevice(backends []string, useGPU, osl bool) string {
	if !useGPU || len(backends) == 0 {
		return "CPU"
	}
	if osl {
		if contains(backends, "OPTIX") {
			return "OPTIX"
		}
		return "CPU"
	}
	return backends[0]
}

// denoiseClass is how a computer denoises a file: "none" when the file does
// not denoise, "" when not known (an older version, or Blender did not say).
func denoiseClass(p DeviceProbe, d *DenoiseInfo, useGPU, osl bool) string {
	if d == nil || !d.On {
		return "none"
	}
	g := "0"
	if d.GPU {
		g = "1"
	}
	c := p.Denoise[renderDevice(p.Backends, useGPU, osl)+"|"+d.Denoiser+"|"+g]
	if c == "failed" {
		return ""
	}
	return c
}
