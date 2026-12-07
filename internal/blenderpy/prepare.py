# RenderRanch: prepare a .blend for the farm.
#
# Run as: blender -b <file.blend> --factory-startup --python prepare.py -- <out.blend> <out.json>
#
# 1. Reads the render settings of the active scene (what the user sees in the app).
# 2. Packs every external file Blender can pack (images, sounds, fonts, linked
#    libraries) into a self-contained copy, so workers need nothing but that copy.
# 3. Lists what could not be packed (caches, movie clips...) as warnings.
import bpy
import json
import os
import sys

argv = sys.argv[sys.argv.index("--") + 1:]
out_blend, out_json = argv[0], argv[1]

info = {"warnings": [], "errors": []}
src_path = bpy.data.filepath
src_dir = os.path.dirname(src_path)


def absp(p, lib=None):
    try:
        return os.path.normpath(bpy.path.abspath(p, library=lib))
    except Exception:
        return p


scene = bpy.context.scene
r = scene.render
info["scene"] = scene.name
info["scenes"] = [s.name for s in bpy.data.scenes]
info["blender_version"] = bpy.app.version_string
info["file_version"] = "%d.%d" % tuple(bpy.data.version[:2])
info["frame_start"] = scene.frame_start
info["frame_end"] = scene.frame_end
info["frame_step"] = scene.frame_step
info["fps"] = r.fps / r.fps_base
info["fps_num"] = r.fps
info["fps_base"] = r.fps_base
info["resolution_x"] = r.resolution_x
info["resolution_y"] = r.resolution_y
info["resolution_percentage"] = r.resolution_percentage
info["engine"] = r.engine
info["camera"] = scene.camera.name if scene.camera else ""
info["film_transparent"] = bool(r.film_transparent)
info["use_compositing"] = bool(getattr(r, "use_compositing", False))

ims = r.image_settings
media_type = getattr(ims, "media_type", "")
info["file_format"] = ims.file_format
info["is_movie"] = media_type == "VIDEO" or ims.file_format in ("FFMPEG", "AVI_JPEG", "AVI_RAW")
info["color_mode"] = ims.color_mode
# The extension Blender gives this output (".exr", ".mkv"...), for formats
# the app has no name for and for videos (the container).
info["file_ext"] = r.file_extension
if info["is_movie"]:
    # Blender names the video after its container (file_extension says
    # ".png" for videos).
    info["file_ext"] = {"MPEG1": ".mpg", "MPEG2": ".dvd", "MPEG4": ".mp4", "AVI": ".avi", "QUICKTIME": ".mov", "DV": ".dv",
                        "FLASH": ".flv", "MKV": ".mkv", "OGG": ".ogv", "WEBM": ".webm"}.get(getattr(r.ffmpeg, "format", ""), ".mp4")
info["output_path"] = r.filepath

samples = None
if r.engine == "CYCLES":
    samples = scene.cycles.samples
    info["cycles_device"] = scene.cycles.device
    info["osl"] = bool(getattr(scene.cycles, "shading_system", False))
    c = scene.cycles
    info["denoise"] = {
        "on": bool(getattr(c, "use_denoising", False)) and any(vl.use and getattr(getattr(vl, "cycles", None), "use_denoising", True) for vl in scene.view_layers),
        "denoiser": str(getattr(c, "denoiser", "")),
        "gpu": bool(getattr(c, "denoising_use_gpu", False)),
    }
elif "EEVEE" in r.engine:
    samples = getattr(scene.eevee, "taa_render_samples", None)
info["samples"] = samples

has_sound = False
se = scene.sequence_editor
if se and getattr(r, "use_sequencer", True):  # without it, Blender's video has no strip sound
    strips = se.strips_all if hasattr(se, "strips_all") else getattr(se, "sequences_all", [])
    has_sound = any(s.type == "SOUND" and not s.mute for s in strips)
# Speakers are heard in Blender's video output too.
has_sound = has_sound or any(o.type == "SPEAKER" and getattr(o.data, "sound", None) and not getattr(o.data, "muted", False) for o in scene.objects)
info["has_sound"] = has_sound

if getattr(r, "use_multiview", False):
    info["errors"].append("The file renders in stereo 3D (Output Properties > Stereoscopy), which the farm does not support yet. Turn Stereoscopy off to render it here.")

if scene.camera is None:
    info["errors"].append("The scene has no active camera, so Blender cannot render it. Set one in Blender (select a camera, Ctrl+Numpad 0) and save.")

# --- Pack everything Blender can pack ---------------------------------------
missing = []
for img in bpy.data.images:
    if img.source in ("FILE", "SEQUENCE", "TILED") and img.filepath and not img.packed_file:
        p = absp(img.filepath, img.library)
        if img.source == "FILE" and not os.path.exists(p):
            missing.append(p)
for snd in bpy.data.sounds:
    if snd.filepath and not snd.packed_file and not os.path.exists(absp(snd.filepath, snd.library)):
        missing.append(absp(snd.filepath, snd.library))
for lib in bpy.data.libraries:
    if not os.path.exists(absp(lib.filepath)):
        missing.append(absp(lib.filepath))
for p in sorted(set(missing)):
    info["warnings"].append("Missing file (renders without it): " + p)

if bpy.data.libraries:
    try:
        bpy.ops.file.pack_libraries()
    except Exception as e:  # noqa: BLE001
        info["warnings"].append("Could not pack linked .blend libraries: %s" % e)
try:
    bpy.ops.file.pack_all()
except Exception as e:  # noqa: BLE001
    info["warnings"].append("Some files could not be packed: %s" % e)

for img in bpy.data.images:
    if img.source in ("SEQUENCE", "TILED") and not img.packed_file and img.filepath:
        info["warnings"].append("Image sequence or UDIM textures cannot be packed; workers will not see: " + absp(img.filepath, img.library))
for clip in bpy.data.movieclips:
    info["warnings"].append("Movie clips cannot be packed; workers will not see: " + absp(clip.filepath, clip.library))
for lib in bpy.data.libraries:
    if not lib.packed_file:
        info["warnings"].append("Linked library still external; workers will not see: " + absp(lib.filepath))

# External caches (physics, fluids, Alembic/USD, volumes) live outside the file.
for ob in bpy.data.objects:
    for md in ob.modifiers:
        t = md.type
        if t == "FLUID" and getattr(md, "fluid_type", "") == "DOMAIN":
            info["warnings"].append("Fluid cache of '%s' is stored outside the .blend; bake it into a mesh or it renders unbaked on workers." % ob.name)
        elif t == "MESH_SEQUENCE_CACHE":
            info["warnings"].append("'%s' reads an Alembic/USD cache from disk; workers will not see it." % ob.name)
        elif t in ("CLOTH", "SOFT_BODY", "DYNAMIC_PAINT", "PARTICLE_SYSTEM"):
            pc = None
            if t == "CLOTH":
                pc = md.point_cache
            elif t == "SOFT_BODY":
                pc = md.point_cache
            elif t == "PARTICLE_SYSTEM":
                pc = md.particle_system.point_cache
            if pc is not None and getattr(pc, "use_disk_cache", False):
                info["warnings"].append("'%s' uses a disk cache; workers recompute the simulation instead (slower, same result if deterministic)." % ob.name)
for vol in getattr(bpy.data, "volumes", []):
    info["warnings"].append("Volume '%s' reads OpenVDB files from disk; workers will not see them." % vol.name)
for cf in bpy.data.cache_files:
    info["warnings"].append("Cache file '%s' is read from disk; workers will not see it." % absp(cf.filepath))

if info["is_movie"]:
    info["warnings"].append("The file is set to render a video. The farm renders still frames (PNG) and builds the video at the end, so every computer can share the work.")

try:
    bpy.ops.file.make_paths_relative()
except Exception:
    pass

# --- Does this file need a computer that trusts the farm's files? ----------
# Computers that do not trust the farm (the default) render with Python off
# and ignore files outside the .blend (setup_render.py). A file that relies
# on either goes only to trusted computers (this one, and those with "Trust
# this farm's files" on), so no computer renders it differently.
trust = []


def network(fp):
    # Windows reads two leading separators (\\, \/, /\) as a network path;
    # Blender reads only "//" as "next to the .blend".
    return len(fp) > 2 and fp[0] in "\\/" and fp[1] in "\\/" and not fp.startswith("//")


def remote_drive(fp):
    if os.name != "nt" or len(fp) < 2 or fp[1] != ":":
        return False
    try:
        import ctypes
        return ctypes.windll.kernel32.GetDriveTypeW(fp[:2] + "\\") == 4  # DRIVE_REMOTE
    except Exception:
        return False


def outside(fp):
    """A path a trusted computer may read and an untrusted one ignores."""
    if not fp or fp.startswith("//"):
        return False
    if network(fp) or remote_drive(fp):
        return True
    return os.path.isabs(fp) and (os.path.exists(fp) or os.path.isdir(os.path.dirname(fp)))


# Packed data keeps its old path as a label; a network label would only make
# the other computers refuse the file, so it becomes a plain file name.
for coll in ("images", "sounds", "fonts"):
    for idb in getattr(bpy.data, coll, []):
        fp = getattr(idb, "filepath", "") or ""
        if getattr(idb, "packed_file", None) is not None and network(fp):
            try:
                if hasattr(idb, "filepath_raw"):
                    idb.filepath_raw = "//" + os.path.basename(fp.replace("\\", "/"))
                else:
                    idb.filepath = "//" + os.path.basename(fp.replace("\\", "/"))
            except Exception:
                pass

# A path missing here but present on some other computer would render
# differently on computers that trust the farm (they read it) and the others
# (they ignore it): it is missing for this render everywhere.
for coll in ("images", "movieclips", "sounds", "volumes", "cache_files", "fonts"):
    for idb in getattr(bpy.data, coll, []):
        fp = getattr(idb, "filepath", "") or ""
        if getattr(idb, "packed_file", None) is not None or getattr(idb, "packed_files", None):
            continue
        if fp and not fp.startswith("//") and (os.path.isabs(fp) or network(fp)) and not outside(fp):
            try:
                if hasattr(idb, "filepath_raw"):
                    idb.filepath_raw = ""
                else:
                    idb.filepath = ""
            except Exception:
                pass


def blank_missing(obj, attr="filepath"):
    fp = getattr(obj, attr, "") or ""
    if fp and not fp.startswith("//") and (os.path.isabs(fp) or network(fp)) and not outside(fp):
        try:
            setattr(obj, attr, "")
        except Exception:
            pass


node_owners = list(bpy.data.materials) + list(bpy.data.worlds) + list(bpy.data.lights) + list(bpy.data.textures) + list(bpy.data.linestyles)
for t in list(bpy.data.node_groups) + [getattr(o, "node_tree", None) for o in node_owners]:
    for n in (t.nodes if t is not None else []):
        if n.bl_idname in ("ShaderNodeTexIES", "ShaderNodeScript"):
            blank_missing(n)
for ob in bpy.data.objects:
    for md in ob.modifiers:
        if md.type == "OCEAN":
            blank_missing(md)
        pcs = [getattr(md, "point_cache", None)]
        if md.type == "PARTICLE_SYSTEM":
            pcs.append(md.particle_system.point_cache)
        for pc in pcs:
            if pc is not None and getattr(pc, "use_external", False):
                blank_missing(pc)

ext = []
try:
    ext = [fp for fp in bpy.utils.blend_paths(absolute=False, packed=False, local=False) if outside(fp)]
except Exception:
    pass
for ob in bpy.data.objects:
    for md in ob.modifiers:
        if md.type == "FLUID" and getattr(md, "fluid_type", "") == "DOMAIN":
            d = getattr(md.domain_settings, "cache_directory", "")
            if outside(d):
                ext.append(d)

trees = [getattr(sc, a, None) for sc in bpy.data.scenes for a in ("node_tree", "compositing_node_group")]
fo_local = []
fo_out = []  # File Output folders: written, not read
for t in trees:
    if t is None or not info["use_compositing"]:
        continue
    for n in t.nodes:
        if n.bl_idname == "CompositorNodeOutputFile" and not n.mute:
            d = getattr(n, "base_path", None) or getattr(n, "directory", "") or ""
            if outside(d):
                ext.append(d)
                fo_out.append(d)
            else:
                fo_local.append(n.name)
if fo_local:
    info["warnings"].append("File Output node '%s' saves its images on the computer that renders each frame; the farm collects only the main image." % fo_local[0])
if ext:
    trust.append("it reads files outside the .blend (%s)" % ext[0])
# Files read from outside that exist here: a trusted computer that cannot
# read them (no such drive or share) hands its frames to the others instead
# of rendering without them.
def read_path(fp):
    # A tiled texture: its first tile stands for the set.
    for tok in ("<UDIM>", "<UVTILE>"):
        if tok in fp:
            fp = fp.replace(tok, "1001" if tok == "<UDIM>" else "u1_v1")
    return fp if os.path.exists(fp) else ""


info["read_paths"] = sorted({read_path(fp) for fp in ext if fp not in fo_out} - {""})[:200]

py = []
owners = []
for attr in dir(bpy.data):
    coll = getattr(bpy.data, attr, None)
    if isinstance(coll, bpy.types.bpy_prop_collection) and attr not in ("window_managers", "screens", "workspaces"):
        try:
            owners.extend(coll)
        except Exception:
            pass
owners += [getattr(o, "node_tree", None) for o in owners if getattr(o, "node_tree", None) is not None]
for idb in owners:
    ad = getattr(idb, "animation_data", None)
    for fc in (ad.drivers if ad else []):
        d = fc.driver
        if d.type == "SCRIPTED" and not getattr(d, "is_simple_expression", False):
            if "a Python driver on '%s'" % idb.name not in py:
                py.append("a Python driver on '%s'" % idb.name)
            break
for t in bpy.data.texts:
    if t.use_module:
        py.append("the script '%s'" % t.name)
if py:
    trust.append("it runs Python (%s)" % ", ".join(py[:3]))
info["needs_trust"] = bool(trust)
info["trust_checked"] = True
info["trust_reasons"] = trust

os.makedirs(os.path.dirname(out_blend), exist_ok=True)
bpy.ops.wm.save_as_mainfile(filepath=out_blend, copy=True, compress=True, relative_remap=False)
info["packed_size"] = os.path.getsize(out_blend)

with open(out_json, "w", encoding="utf-8") as f:
    json.dump(info, f, indent=1)
print("RR_PREPARE_OK")
