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
info["output_path"] = r.filepath

samples = None
if r.engine == "CYCLES":
    samples = scene.cycles.samples
    info["cycles_device"] = scene.cycles.device
elif "EEVEE" in r.engine:
    samples = getattr(scene.eevee, "taa_render_samples", None)
info["samples"] = samples

has_sound = False
se = scene.sequence_editor
if se:
    strips = se.strips_all if hasattr(se, "strips_all") else getattr(se, "sequences_all", [])
    has_sound = any(s.type == "SOUND" and not s.mute for s in strips)
info["has_sound"] = has_sound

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

os.makedirs(os.path.dirname(out_blend), exist_ok=True)
bpy.ops.wm.save_as_mainfile(filepath=out_blend, copy=True, compress=True, relative_remap=False)
info["packed_size"] = os.path.getsize(out_blend)

with open(out_json, "w", encoding="utf-8") as f:
    json.dump(info, f, indent=1)
print("RR_PREPARE_OK")
