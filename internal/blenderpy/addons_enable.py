# RenderRanch: turn on exactly the add-ons the server's Blender has on,
# before the .blend is opened (as when Blender starts with them).
# Run before the .blend on the command line, with Blender's --factory-startup;
# the list comes from RR_RENDER_OPTS ("addons"). A computer where one of them
# cannot be turned on hands its frames to the others.
import json
import os
import sys

import addon_utils
import bpy

opts = json.loads(os.environ.get("RR_RENDER_OPTS", "{}"))
want = opts.get("addons")


def ensure_repo(module):
    # An extension from a repository the factory settings do not have
    # (bl_ext.<repo>.<name>): add that repository, in the extensions folder.
    parts = module.split(".")
    if len(parts) < 3 or parts[0] != "bl_ext":
        return
    try:
        repos = bpy.context.preferences.extensions.repos
        if any(r.module == parts[1] for r in repos):
            return
        base = os.environ.get("BLENDER_USER_EXTENSIONS") or bpy.utils.user_resource("EXTENSIONS")
        repos.new(name=parts[1], module=parts[1], custom_directory=os.path.join(base, parts[1]), source="USER")
    except Exception as e:  # noqa: BLE001
        print("RR_ADDON_FAILED %s: %s" % (module, e), flush=True)


if want is not None:
    for m in list(bpy.context.preferences.addons.keys()):
        if m not in want:
            addon_utils.disable(m, default_set=True)
    for m in want:
        if m in bpy.context.preferences.addons:
            continue
        mod = None
        ensure_repo(m)
        try:
            mod = addon_utils.enable(m, default_set=True, persistent=True)
        except Exception as e:  # noqa: BLE001
            print("RR_ADDON_FAILED %s: %s" % (m, e), flush=True)
        if (mod is None or m not in bpy.context.preferences.addons) and opts.get("soft"):
            print("RR_ADDON_FAILED %s" % m, flush=True)
            continue  # checking: go on without it
        if mod is None or m not in bpy.context.preferences.addons:
            print("RR_ERROR the add-on %s does not work on this computer: the other computers render these frames" % m, flush=True)
            sys.stdout.flush()
            os._exit(3)
    print("RR_ADDONS %s" % ",".join(sorted(bpy.context.preferences.addons.keys())), flush=True)
