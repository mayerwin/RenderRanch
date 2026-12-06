# RenderRanch: applies the job's settings before Blender renders.
#
# Run by the worker as:
#   blender -b --disable-autoexec job.blend --python setup_render.py -o <dir>/frame_##### -f 1..5
# (--enable-autoexec when this computer trusts the farm's files, RR_TRUST_BLEND=1)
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

# A file from another computer may only produce the frames: nothing else it
# could write on this computer (File Output nodes, fluid caches pointed at
# any folder) goes anywhere but a scratch folder. Skipped when this
# computer trusts the farm's files (the server's own worker, or "Trust this
# farm's files"), so those renders keep their extra outputs.
if os.environ.get("RR_TRUST_BLEND") != "1":
    import tempfile
    scratch = tempfile.mkdtemp(prefix="rr-")
    trees, seen = [], set()
    owners = list(bpy.data.materials) + list(bpy.data.worlds) + list(bpy.data.lights) + list(bpy.data.textures) + list(bpy.data.linestyles)
    for t in list(bpy.data.node_groups) + [getattr(s, attr, None) for s in bpy.data.scenes for attr in ("node_tree", "compositing_node_group")] + [getattr(o, "node_tree", None) for o in owners]:
        if t is not None and t.as_pointer() not in seen:
            seen.add(t.as_pointer())
            trees.append(t)
    for t in trees:
        for n in t.nodes:
            if n.bl_idname == "CompositorNodeOutputFile":
                n.mute = True
    # External files the server could not pack point at the server's disk:
    # on this computer such a path could only reach this computer's own
    # files or a network share, so they are not read.
    def network(fp):
        # Windows reads two leading separators (\\, \/, /\) as a network
        # path; Blender reads only "//" as "next to the .blend".
        return len(fp) > 2 and fp[0] in "\\/" and fp[1] in "\\/" and not fp.startswith("//")

    def outside(fp):
        if not fp or fp.startswith("//"):
            return False
        return os.path.isabs(fp) or network(fp)

    def blank(obj, attr="filepath"):
        try:
            if outside(getattr(obj, attr, "") or ""):
                setattr(obj, attr, "")
        except Exception:
            pass

    for coll in ("images", "movieclips", "sounds", "volumes", "cache_files", "fonts"):
        for idb in getattr(bpy.data, coll, []):
            if getattr(idb, "packed_file", None) is None and not getattr(idb, "packed_files", None):
                blank(idb)
    for t in trees:
        for n in t.nodes:
            if n.bl_idname in ("ShaderNodeTexIES", "ShaderNodeScript"):
                blank(n)
    for ob in bpy.data.objects:
        for md in ob.modifiers:
            if md.type == "OCEAN":
                blank(md)
            pcs = [getattr(md, "point_cache", None)]
            if md.type == "PARTICLE_SYSTEM":
                pcs.append(md.particle_system.point_cache)
            for pc in pcs:
                if pc is not None and getattr(pc, "use_external", False):
                    blank(pc)
    # Last check, over every path Blender knows: a network path left anywhere
    # stops this render before Blender reads it.
    left = [fp for fp in bpy.utils.blend_paths(absolute=False, packed=False, local=False) if network(fp)]
    if left:
        print("RR_ERROR the .blend file refers to a network path (%s): not rendering it" % left[0], flush=True)
        sys.stdout.flush()
        os._exit(3)
    for ob in bpy.data.objects:
        for md in ob.modifiers:
            if md.type == "FLUID" and getattr(md, "fluid_type", "") == "DOMAIN":
                try:
                    md.domain_settings.cache_directory = scratch
                except Exception:
                    pass

# A PNG copy of each frame for the video, when the frames are not PNG: the
# server builds the video from these and never opens the other formats.
# Made here from the frame just written, with the scene's colour settings for
# float formats (EXR, HDR) and as-is for display-ready ones (JPEG, TIFF...).
if opts.get("video_png"):
    # A copy of the scene carries every colour setting (view transform,
    # look, exposure, gamma, white balance, curves, display).
    tw = scene.copy()
    tw.name = "rr_png"
    if ims.file_format not in ("OPEN_EXR", "OPEN_EXR_MULTILAYER", "HDR"):
        # Display-ready frames already have the view applied: copy as-is.
        vs = tw.view_settings
        vs.view_transform = "Standard"
        vs.look = "None"
        vs.exposure, vs.gamma = 0.0, 1.0
        vs.use_curve_mapping = False
        if hasattr(vs, "use_white_balance"):
            vs.use_white_balance = False
    tw.render.image_settings.file_format = "PNG"
    tw.render.image_settings.color_depth = "8"
    tw.render.image_settings.color_mode = "RGBA" if r.film_transparent else "RGB"

    def rr_png_copy(sc, *args):
        # The output folder (-o) is known only now: it comes after this
        # script on Blender's command line.
        src = sc.render.frame_path(frame=sc.frame_current)
        twin_dir = os.path.join(os.path.dirname(src), "png")
        dst = os.path.join(twin_dir, "frame_%05d.png" % sc.frame_current)
        try:
            os.makedirs(twin_dir, exist_ok=True)
            img = bpy.data.images.load(src, check_existing=False)
            img.save_render(dst, scene=tw)
            bpy.data.images.remove(img)
            print("RR_PNG " + dst, flush=True)
        except Exception as e:  # noqa: BLE001
            print("RR_PNG_FAILED %s" % e, flush=True)

    bpy.app.handlers.render_write.append(rr_png_copy)

print("RR_DEVICE %s" % device_note, flush=True)
