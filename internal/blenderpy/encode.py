# RenderRanch: turn the rendered frames into a video.
#
# Run as: blender -b --factory-startup --python encode.py -- <job.json>
# job.json: {"frames": [abs paths in order], "out": "x.mp4", "blend": "packed.blend" or "",
#            "scene": "Scene", "movie": true/false, "audio": true/false,
#            "frame_start": 1, "frame_end": 250, "fps_num": 24, "fps_base": 1.0}
#
# movie: the .blend's own output is a video. The video is then written by
# Blender with the file's own settings (container, codec, quality, bit depth,
# colour mode, audio), as Blender writes it when it renders the file on one
# computer: the frames already hold the file's colour management (Blender
# saved them with it), so they go into the video unchanged.
# Otherwise (the file renders images) the video is an extra: an H.264 MP4 of
# the frames as they look in Blender.
import bpy
import json
import os
import sys

job = json.load(open(sys.argv[sys.argv.index("--") + 1:][0], encoding="utf-8"))
frames = job["frames"]
movie = bool(job.get("movie"))


def try_set(obj, attr, value):
    try:
        setattr(obj, attr, value)
    except Exception:  # noqa: BLE001
        pass


src = None
if job.get("blend"):
    bpy.ops.wm.open_mainfile(filepath=job["blend"], load_ui=False)
    src = bpy.context.scene
    if job.get("scene") and job["scene"] in bpy.data.scenes:
        src = bpy.data.scenes[job["scene"]]
        bpy.context.window.scene = src

audio_file = ""
if src is not None and job.get("audio") and not (movie and src.render.ffmpeg.audio_codec == "NONE"):
    # The scene's sound, mixed by Blender at the file's own rate and
    # channels, kept lossless (32-bit float WAV) until the video encoder.
    try:
        if "frame_start" in job:
            src.frame_start = int(job["frame_start"])
            # A little past the last frame: Blender's video writer takes
            # sound slightly beyond it, as when it renders the file itself.
            src.frame_end = int(job["frame_end"]) + int(round(src.render.fps / src.render.fps_base))
        audio_file = os.path.splitext(job["out"])[0] + ".audio.wav"
        sff = src.render.ffmpeg
        bpy.ops.sound.mixdown(filepath=audio_file, container="WAV", codec="PCM", format="F32",
                              mixrate=int(sff.audio_mixrate), channels=sff.audio_channels, check_existing=False)
        if not os.path.exists(audio_file):
            audio_file = ""
    except Exception as e:  # noqa: BLE001
        print("RR_AUDIO_SKIPPED %s" % e, flush=True)
        audio_file = ""

if src is not None:
    # A new scene with the file's settings (output, colour, frame rate,
    # audio) and nothing in it: no object is evaluated while encoding.
    bpy.ops.scene.new(type="EMPTY")
    scene = bpy.context.scene
    try_set(scene, "audio_volume", 1.0)  # the mixdown applied it already
else:
    bpy.ops.wm.read_factory_settings(use_empty=True)
    scene = bpy.context.scene
r = scene.render
r.fps = int(job["fps_num"])
r.fps_base = float(job.get("fps_base", 1.0))

# The frames' own size (as Blender rendered them, border crop included).
first = bpy.data.images.load(frames[0], check_existing=False)
fw, fh = first.size[0], first.size[1]
bpy.data.images.remove(first)
if not movie:
    fw -= fw % 2  # H.264 4:2:0 needs even sizes
    fh -= fh % 2
r.resolution_x, r.resolution_y, r.resolution_percentage = fw, fh, 100
r.use_border = False
r.use_stamp = False  # burnt into the frames already when the file asks for it
r.use_sequencer = True
r.use_compositing = False
try_set(r, "use_multiview", False)

# The frames are display-ready (the file's view transform, look, exposure,
# white balance and curves were applied when Blender saved them): they go
# into the video unchanged.
vs = scene.view_settings
try_set(scene.display_settings, "display_device", "sRGB")
vs.view_transform = "Standard"
vs.look = "None"
vs.exposure, vs.gamma = 0.0, 1.0
vs.use_curve_mapping = False
try_set(vs, "use_white_balance", False)
scene.sequencer_colorspace_settings.name = "sRGB"
ims = r.image_settings
try_set(ims, "color_management", "FOLLOW_SCENE")

se = scene.sequence_editor_create()
coll = se.strips if hasattr(se, "strips") else se.sequences
strip = coll.new_image(name="frames", filepath=frames[0], channel=1, frame_start=1)
for f in frames[1:]:
    strip.elements.append(os.path.basename(f))
try_set(strip.colorspace_settings, "name", "sRGB")
scene.frame_start = 1
scene.frame_end = len(frames)
scene.frame_step = 1

if audio_file:
    coll.new_sound(name="audio", filepath=audio_file, channel=2, frame_start=1)

# Changing the format resets the colour mode and bit depth: keep the file's.
mode, depth = ims.color_mode, ims.color_depth
if getattr(ims, "media_type", "VIDEO") != "VIDEO":
    ims.media_type = "VIDEO"
if ims.file_format != "FFMPEG":
    ims.file_format = "FFMPEG"
if movie:
    try_set(ims, "color_mode", mode)
    try_set(ims, "color_depth", depth)
ff = r.ffmpeg
ff.use_autosplit = False  # one file
if not movie:
    ff.format = "MPEG4"
    ff.codec = "H264"
    ff.constant_rate_factor = "HIGH"
    ff.ffmpeg_preset = "GOOD"
    ff.gopsize = max(1, int(round(r.fps / r.fps_base)))
    ims.color_mode = "RGB"
    try_set(ims, "color_depth", "8")
    ff.audio_codec = "AAC" if audio_file else "NONE"
    if audio_file:
        ff.audio_bitrate = 192
elif not audio_file:
    ff.audio_codec = "NONE"

tmp_out = job["out"] + ".part"
r.filepath = tmp_out
r.use_file_extension = False
bpy.ops.render.render(animation=True)

if not os.path.exists(tmp_out):
    print("RR_ERROR Blender wrote no video", flush=True)
    sys.exit(1)
if os.path.exists(job["out"]):
    os.remove(job["out"])
os.replace(tmp_out, job["out"])
if audio_file and os.path.exists(audio_file):
    os.remove(audio_file)
print("RR_ENCODE_OK", flush=True)
