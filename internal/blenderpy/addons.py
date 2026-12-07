# RenderRanch: the add-ons enabled in this Blender (the user's preferences),
# so every computer renders with the same ones. Add-ons that are not part of
# Blender are packed for the other computers.
#
# Run as: blender -b --python addons.py -- <out.json> <out.zip>
import bpy
import json
import os
import sys
import zipfile

out_json, out_zip = sys.argv[sys.argv.index("--") + 1:][:2]
LIMIT = 300 << 20  # bigger add-ons stay on this computer


def norm(p):
    return os.path.normcase(os.path.abspath(p))


# Blender's own folders: add-ons there are part of every copy of this version.
roots = {norm(os.path.dirname(bpy.app.binary_path))}
for kind in ("LOCAL", "SYSTEM"):
    try:
        r = bpy.utils.resource_path(kind)
        if r:
            roots.add(norm(r))
    except Exception:
        pass


def bundled(path):
    p = norm(path)
    return any(p == r or p.startswith(r + os.sep) for r in roots)


res = {"enabled": [], "shipped": [], "too_big": []}
total = 0
z = None
for name in sorted(bpy.context.preferences.addons.keys()):
    res["enabled"].append(name)
    mod = sys.modules.get(name)
    f = getattr(mod, "__file__", None) if mod else None
    if not f or bundled(f):
        continue
    f = os.path.abspath(f)
    if name.startswith("bl_ext.") and name.count(".") >= 2:
        _, repo, pkg = name.split(".", 2)
        dest = "extensions/%s/%s" % (repo, pkg)
    else:
        dest = "scripts/addons/%s" % name
    files = []
    if os.path.basename(f) == "__init__.py":
        src = os.path.dirname(f)
        for d, dirs, names in os.walk(src):
            dirs[:] = [x for x in dirs if x != "__pycache__"]
            for n in names:
                full = os.path.join(d, n)
                files.append((full, dest + "/" + os.path.relpath(full, src).replace(os.sep, "/")))
    else:
        files.append((f, dest + ".py"))
    size = sum(os.path.getsize(a) for a, _ in files)
    if total + size > LIMIT:
        res["too_big"].append(name)
        continue
    if z is None:
        z = zipfile.ZipFile(out_zip, "w", zipfile.ZIP_DEFLATED)
    for a, b in files:
        z.write(a, b)
    total += size
    res["shipped"].append(name)
# Python packages (wheels) of the extensions sent: where Blender installed them.
if any(n.startswith("bl_ext.") for n in res["shipped"]):
    try:
        local = os.path.join(bpy.utils.user_resource("EXTENSIONS"), ".local")
    except Exception:
        local = ""
    if local and os.path.isdir(local):
        files = []
        for d, dirs, names in os.walk(local):
            dirs[:] = [x for x in dirs if x != "__pycache__"]
            for n in names:
                full = os.path.join(d, n)
                files.append((full, "extensions/.local/" + os.path.relpath(full, local).replace(os.sep, "/")))
        size = sum(os.path.getsize(a) for a, _ in files)
        if total + size <= LIMIT:
            for a, b in files:
                z.write(a, b)
            total += size
        else:
            res["wheels_too_big"] = True
if z is not None:
    z.close()
json.dump(res, open(out_json, "w", encoding="utf-8"))
print("RR_ADDONS_OK", flush=True)
