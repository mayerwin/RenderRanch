# RenderRanch: applies the job's settings before Blender renders.
#
# Run by the worker as:
#   blender -b job.blend -y --python setup_render.py -o <dir>/frame_##### -f 1..5
# Options come from the RR_RENDER_OPTS environment variable (JSON).
import bpy
import json
import os

opts = json.loads(os.environ.get("RR_RENDER_OPTS", "{}"))
scene = bpy.context.scene
r = scene.render

if opts.get("resolution_percentage"):
    r.resolution_percentage = int(opts["resolution_percentage"])

ims = r.image_settings
is_movie = getattr(ims, "media_type", "") == "VIDEO" or ims.file_format in ("FFMPEG", "AVI_JPEG", "AVI_RAW")
if is_movie or opts.get("force_png"):
    if hasattr(ims, "media_type"):
        ims.media_type = "IMAGE"
    ims.file_format = "PNG"
    ims.color_mode = "RGBA" if r.film_transparent else "RGB"
    ims.color_depth = "8"
    ims.compression = 15
r.use_file_extension = True
r.use_overwrite = True
r.use_placeholder = False

samples = opts.get("samples")
device_note = "CPU"
if r.engine == "CYCLES":
    if samples:
        scene.cycles.samples = int(samples)
    if opts.get("use_gpu", True):
        prefs = bpy.context.preferences.addons["cycles"].preferences
        chosen = None
        for backend in ("OPTIX", "CUDA", "HIP", "ONEAPI", "METAL"):
            try:
                prefs.compute_device_type = backend
            except TypeError:
                continue
            try:
                prefs.refresh_devices()
            except AttributeError:
                prefs.get_devices()
            gpus = [d for d in prefs.devices if d.type == backend]
            if gpus:
                for d in prefs.devices:
                    d.use = d.type == backend
                chosen = backend + ": " + ", ".join(d.name for d in gpus)
                if backend == "ONEAPI" and hasattr(prefs, "use_oneapirt"):
                    # Intel hardware ray tracing needs an extra driver package on
                    # Linux (intel-level-zero-gpu-raytracing); without it Cycles
                    # refuses to start, so only use it when the library is there.
                    import ctypes.util
                    import sys
                    if sys.platform.startswith("linux") and not ctypes.util.find_library("ze_intel_gpu_raytracing"):
                        prefs.use_oneapirt = False
                        chosen += " (no hardware ray tracing)"
                break
        if chosen:
            scene.cycles.device = "GPU"
            device_note = chosen
        else:
            prefs.compute_device_type = "NONE"
            scene.cycles.device = "CPU"
    else:
        scene.cycles.device = "CPU"
elif "EEVEE" in r.engine:
    device_note = "GPU (EEVEE)"
    if samples:
        scene.eevee.taa_render_samples = int(samples)

threads = opts.get("threads")
if threads:
    r.threads_mode = "FIXED"
    r.threads = int(threads)

print("RR_DEVICE %s" % device_note, flush=True)
