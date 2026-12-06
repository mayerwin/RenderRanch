# RenderRanch: turn the rendered frames into an MP4 (H.264).
#
# Run as: blender -b --factory-startup --python encode.py -- <job.json>
# job.json: {"frames": [abs paths in order], "fps": 24.0, "out": "x.mp4",
#            "fps_num": 24, "fps_base": 1.0, "width": 1920, "height": 1080, "audio_blend": "packed.blend" or ""}
import bpy
import json
import os
import sys

job = json.load(open(sys.argv[sys.argv.index("--") + 1:][0], encoding="utf-8"))
frames = job["frames"]

audio_file = ""
if job.get("audio_blend"):
    # Mix the original scene's sound down to a FLAC first.
    try:
        bpy.ops.wm.open_mainfile(filepath=job["audio_blend"], load_ui=False)
        sc = bpy.context.scene
        if job.get("scene") and job["scene"] in bpy.data.scenes:
            sc = bpy.data.scenes[job["scene"]]
            bpy.context.window.scene = sc
        # Only the rendered range, so the sound starts with the first frame.
        if "frame_start" in job:
            sc.frame_start = int(job["frame_start"])
            sc.frame_end = int(job["frame_end"])
        audio_file = os.path.splitext(job["out"])[0] + ".audio.flac"
        bpy.ops.sound.mixdown(filepath=audio_file, container="FLAC", codec="FLAC", check_existing=False)
        if not os.path.exists(audio_file):
            audio_file = ""
    except Exception as e:  # noqa: BLE001
        print("RR_AUDIO_SKIPPED %s" % e, flush=True)
        audio_file = ""

bpy.ops.wm.read_factory_settings(use_empty=True)
scene = bpy.context.scene
r = scene.render

r.fps = int(job["fps_num"])
r.fps_base = float(job.get("fps_base", 1.0))
r.resolution_x = int(job["width"])
r.resolution_y = int(job["height"])
r.resolution_percentage = 100
scene.view_settings.view_transform = "Standard"
scene.view_settings.look = "None"
scene.sequencer_colorspace_settings.name = "sRGB"

se = scene.sequence_editor_create()
coll = se.strips if hasattr(se, "strips") else se.sequences
first = frames[0]
strip = coll.new_image(name="frames", filepath=first, channel=1, frame_start=1)
for f in frames[1:]:
    strip.elements.append(os.path.basename(f))
scene.frame_start = 1
scene.frame_end = len(frames)

if audio_file:
    coll.new_sound(name="audio", filepath=audio_file, channel=2, frame_start=1)

ims = r.image_settings
if hasattr(ims, "media_type"):
    ims.media_type = "VIDEO"
ims.file_format = "FFMPEG"
ff = r.ffmpeg
ff.format = "MPEG4"
ff.codec = "H264"
ff.constant_rate_factor = "HIGH"
ff.ffmpeg_preset = "GOOD"
ff.gopsize = max(1, int(round(job["fps"])))
if audio_file:
    ff.audio_codec = "AAC"
    ff.audio_bitrate = 192
else:
    ff.audio_codec = "NONE"
r.use_sequencer = True
r.use_compositing = False

tmp_out = job["out"] + ".part"
r.filepath = tmp_out
r.use_file_extension = False
bpy.ops.render.render(animation=True)

if os.path.exists(job["out"]):
    os.remove(job["out"])
os.replace(tmp_out, job["out"])
if audio_file and os.path.exists(audio_file):
    os.remove(audio_file)
print("RR_ENCODE_OK", flush=True)
