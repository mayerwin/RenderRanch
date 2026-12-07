# RenderRanch: what this computer's Blender uses to render and denoise.
#
#   blender -b --factory-startup --python devices.py -- list
#       prints the GPU back-ends Cycles finds, in the order setup_render.py
#       picks them
#   blender -b --factory-startup --python devices.py --debug-cycles -- <device>|<denoiser>|<0/1>
#       makes a tiny denoised render: Cycles' own log then says which device
#       really denoises ("Denoising on:"). Computers that denoise on the same
#       device give the same pixels.
# One case per Blender process, so a case that crashes Blender (a GPU driver
# fault) loses only that case.
import sys

import bpy

arg = sys.argv[sys.argv.index("--") + 1] if "--" in sys.argv else "list"
prefs = bpy.context.preferences.addons["cycles"].preferences


def use_backend(backend):
    try:
        prefs.compute_device_type = backend
    except TypeError:
        return False
    try:
        prefs.refresh_devices()
    except AttributeError:
        prefs.get_devices()
    found = False
    for d in prefs.devices:
        d.use = d.type == backend
        found = found or d.type == backend
    return found


if arg == "list":
    found = [b for b in ("OPTIX", "CUDA", "HIP", "ONEAPI", "METAL") if use_backend(b)]
    print("RR_BACKENDS " + ",".join(found), flush=True)
else:
    dev, dn, g = arg.split("|")
    scene = bpy.context.scene
    scene.render.engine = "CYCLES"
    r = scene.render
    r.resolution_x = r.resolution_y = 16
    r.resolution_percentage = 100
    c = scene.cycles
    c.samples = 1
    c.use_denoising = True
    if dev == "CPU":
        prefs.compute_device_type = "NONE"
        c.device = "CPU"
    else:
        use_backend(dev)
        c.device = "GPU"
    c.denoiser = dn
    if hasattr(c, "denoising_use_gpu"):
        c.denoising_use_gpu = g == "1"
    bpy.ops.render.render(write_still=False)
    print("RR_DENOISE_DONE", flush=True)
