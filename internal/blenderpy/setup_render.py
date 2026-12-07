# RenderRanch: applies the job's settings before Blender renders.
#
# Run by the worker as:
#   blender -b --factory-startup --enable-autoexec --python addons_enable.py job.blend
#           --python setup_render.py -o <dir>/frame_##### -f 1..5
# Options come from the RR_RENDER_OPTS environment variable (JSON).
import bpy
import json
import os
import sys

opts = json.loads(os.environ.get("RR_RENDER_OPTS", "{}"))
scene = bpy.context.scene
r = scene.render

if opts.get("resolution_percentage"):
    r.resolution_percentage = int(opts["resolution_percentage"])

ims = r.image_settings
is_movie = getattr(ims, "media_type", "") == "VIDEO" or ims.file_format in ("FFMPEG", "AVI_JPEG", "AVI_RAW")
if is_movie or opts.get("force_png"):
    # Frames for a video: lossless PNG with the video's colour mode, and
    # 16 bits when the video has more than 8, so the server's encoder gets
    # what Blender's own video writer would (colour management included:
    # the output's settings stay as they are).
    mode, depth = ims.color_mode, str(ims.color_depth)
    if hasattr(ims, "media_type"):
        ims.media_type = "IMAGE"
    ims.file_format = "PNG"
    ims.color_mode = mode if mode in ("BW", "RGB", "RGBA") else "RGB"
    ims.color_depth = "8" if depth in ("", "8") else "16"
    ims.compression = 15
r.use_file_extension = True
r.use_overwrite = True
r.use_placeholder = False

samples = opts.get("samples")
device_note = "CPU"
chosen_backend = ""
if r.engine == "CYCLES":
    if samples:
        scene.cycles.samples = int(samples)
    if opts.get("use_gpu", True):
        prefs = bpy.context.preferences.addons["cycles"].preferences
        chosen = None
        chosen_backend = ""
        # Open Shading Language runs on the CPU and on OptiX only: elsewhere
        # Blender would render those shaders differently.
        osl = bool(getattr(scene.cycles, "shading_system", False))
        for backend in (("OPTIX",) if osl else ("OPTIX", "CUDA", "HIP", "ONEAPI", "METAL")):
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
                chosen_backend = backend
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

# Denoising: computers with different graphics cards denoise differently.
# The server's card offers the choice: only computers that denoise like the
# server's ("match", checked by the task runner before Blender starts), or
# OpenImageDenoise on the CPU everywhere ("cpu", set here).
if r.engine == "CYCLES":
    c = scene.cycles
    mode = opts.get("denoise_mode")
    if mode == "cpu":
        c.denoiser = "OPENIMAGEDENOISE"
        if hasattr(c, "denoising_use_gpu"):
            c.denoising_use_gpu = False

threads = opts.get("threads")
if threads:
    r.threads_mode = "FIXED"
    r.threads = int(threads)

# Files outside the .blend the server reads: a computer that cannot reach
# one (another drive letter, a share it has no access to) would render
# without it, so it hands these frames to the others.
for fp in opts.get("read_paths") or []:
    if not os.path.exists(fp):
        print("RR_ERROR this computer cannot read %s, which the file uses: the other computers render these frames" % fp, flush=True)
        sys.stdout.flush()
        os._exit(3)

# A PNG copy of each frame for the video, when the frames are not PNG: the
# server builds the video from these and never opens the other formats.
# The frames themselves are untouched. The copy is made here from the frame
# just written: float formats (EXR, HDR) get the scene's colour management,
# as Blender shows the render and writes it to a video; display-ready ones
# (JPEG, TIFF...) already have it and are copied unchanged.
if opts.get("video_png"):
    floats = ims.file_format in ("OPEN_EXR", "OPEN_EXR_MULTILAYER", "HDR")
    # The colour space the frames are written in (an output override can
    # save EXR in another linear space than the scene's).
    frame_space = ""
    if floats and getattr(ims, "color_management", "") == "OVERRIDE" and getattr(ims, "has_linear_colorspace", False):
        frame_space = ims.linear_colorspace_settings.name
    # A copy of the scene carries every colour setting (view transform,
    # look, exposure, gamma, white balance, curves, display).
    tw = scene.copy()
    tw.name = "rr_png"
    tims = tw.render.image_settings
    if hasattr(tims, "media_type"):
        tims.media_type = "IMAGE"
    tims.file_format = "PNG"
    tims.color_depth = "8"
    tims.color_mode = "RGBA" if ims.color_mode == "RGBA" else "RGB"
    if hasattr(tims, "color_management"):
        tims.color_management = "FOLLOW_SCENE"
    if not floats:
        # Display-ready: the pixels pass through unchanged.
        frame_space = "sRGB"
        vs = tw.view_settings
        try:
            tw.display_settings.display_device = "sRGB"
        except Exception:
            pass
        vs.view_transform = "Standard"
        vs.look = "None"
        vs.exposure, vs.gamma = 0.0, 1.0
        vs.use_curve_mapping = False
        if hasattr(vs, "use_white_balance"):
            vs.use_white_balance = False

    def rr_png_copy(sc, *args):
        # The output folder (-o) is known only now: it comes after this
        # script on Blender's command line.
        src = sc.render.frame_path(frame=sc.frame_current)
        twin_dir = os.path.join(os.path.dirname(src), "png")
        dst = os.path.join(twin_dir, "frame_%05d.png" % sc.frame_current)
        try:
            os.makedirs(twin_dir, exist_ok=True)
            img = bpy.data.images.load(src, check_existing=False)
            if frame_space:
                try:
                    img.colorspace_settings.name = frame_space
                except Exception:
                    pass
            img.save_render(dst, scene=tw)
            bpy.data.images.remove(img)
            print("RR_PNG " + dst, flush=True)
        except Exception as e:  # noqa: BLE001
            print("RR_PNG_FAILED %s" % e, flush=True)

    bpy.app.handlers.render_write.append(rr_png_copy)

print("RR_DEVICE %s" % device_note, flush=True)
