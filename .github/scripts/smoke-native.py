#!/usr/bin/env python3
"""Check the native ABI, registration, auth parser, model catalog, and passive resources offline."""
import base64
import ctypes
import json
from argparse import ArgumentParser
from pathlib import Path

from release_metadata import PLUGIN_ID, read_metadata


class Buffer(ctypes.Structure):
    _fields_ = [("ptr", ctypes.c_void_p), ("len", ctypes.c_size_t)]


class HostAPI(ctypes.Structure):
    _fields_ = [("abi_version", ctypes.c_uint32), ("host_ctx", ctypes.c_void_p), ("call", ctypes.c_void_p), ("free_buffer", ctypes.c_void_p)]


class PluginAPI(ctypes.Structure):
    _fields_ = [("abi_version", ctypes.c_uint32), ("call", ctypes.c_void_p), ("free_buffer", ctypes.c_void_p), ("shutdown", ctypes.c_void_p)]


def field(obj, name, default=None):
    normalized = name.replace("_", "").replace("-", "").lower()
    for key, value in obj.items():
        if key.replace("_", "").replace("-", "").lower() == normalized:
            return value
    return default


def smoke(library, version):
    native = ctypes.CDLL(str(library.resolve()))
    native.cliproxy_plugin_init.argtypes = [ctypes.POINTER(HostAPI), ctypes.POINTER(PluginAPI)]
    native.cliproxy_plugin_init.restype = ctypes.c_int
    host = HostAPI(abi_version=1)
    plugin = PluginAPI()
    if native.cliproxy_plugin_init(ctypes.byref(host), ctypes.byref(plugin)) != 0 or plugin.abi_version != 1:
        raise ValueError("native plugin initialization failed")
    call = ctypes.CFUNCTYPE(ctypes.c_int, ctypes.c_char_p, ctypes.c_void_p, ctypes.c_size_t, ctypes.POINTER(Buffer))(plugin.call)
    free = ctypes.CFUNCTYPE(None, ctypes.c_void_p, ctypes.c_size_t)(plugin.free_buffer)
    shutdown = ctypes.CFUNCTYPE(None)(plugin.shutdown)

    def rpc(method, request):
        raw = json.dumps(request).encode("utf-8")
        source = ctypes.create_string_buffer(raw)
        response = Buffer()
        rc = call(method.encode("ascii"), source, len(raw), ctypes.byref(response))
        try:
            envelope = json.loads(ctypes.string_at(response.ptr, response.len))
        finally:
            free(response.ptr, response.len)
        if rc != 0 or envelope.get("ok") is not True:
            raise ValueError(f"native {method} failed")
        return envelope["result"]

    try:
        registration = rpc("plugin.register", {})
        if registration["metadata"]["Name"] != "OMC StepCode OAuth" or registration["metadata"]["Version"] != version:
            raise ValueError("native registration metadata differs from release")
        caps = registration["capabilities"]
        if not all(caps.get(name) for name in ("auth_provider", "model_provider", "executor", "quota_provider", "management_api")):
            raise ValueError("native registration is missing required capabilities")
        if caps.get("executor_input_formats") != ["chat-completions"] or caps.get("executor_output_formats") != ["chat-completions"]:
            raise ValueError("native executor protocol declaration is invalid")
        if any(field(item, "name") == "stepcode_auth_path" for item in field(registration["metadata"], "config_fields", [])):
            raise ValueError("native registration still advertises an unused config field")
        auth = rpc("auth.identifier", {})
        if auth.get("identifier") != "stepcode" or auth.get("identifiers") != ["step_plan", "step_plan_oversea"]:
            raise ValueError("native auth identifiers are incorrect")
        models = field(rpc("model.static", {}), "models", [])
        model_ids = {field(item, "id") for item in models}
        if len(models) < 5 or "step-5" not in model_ids:
            raise ValueError("native fallback model catalog is incomplete")
        auth_raw = json.dumps({"step": {"type": "oauth", "access": "synthetic-key", "refresh": "step-static-credential", "expires": 9223372036854775807, "profile": "step_plan", "uid": "123"}}).encode("utf-8")
        parsed = rpc("auth.parse", {"RawJSON": base64.b64encode(auth_raw).decode("ascii"), "FileName": "stepcode.json"})
        if not field(parsed, "handled") or field(field(parsed, "auth", {}), "provider") != "stepcode":
            raise ValueError("native StepCode auth import failed")
        resources = field(rpc("management.register", {}), "resources", [])
        if [field(item, "path") for item in resources] != ["/logo.png", "/omc.json"]:
            raise ValueError("native passive resource list is incorrect")
        prefix = f"/v0/resource/plugins/{PLUGIN_ID}/"
        logo = rpc("management.handle", {"Method": "GET", "Path": prefix + "logo.png"})
        descriptor = rpc("management.handle", {"Method": "GET", "Path": prefix + "omc.json"})
        if field(logo, "status_code") != 200 or field(descriptor, "status_code") != 200:
            raise ValueError("native passive resources are unavailable")
        print(f"native ABI verified: {library.name}, version={version}, models={len(models)}")
    finally:
        shutdown()


def main():
    parser = ArgumentParser(description=__doc__)
    parser.add_argument("--library", required=True, type=Path)
    parser.add_argument("--version", required=True)
    args = parser.parse_args()
    version, _ = read_metadata(version=args.version)
    smoke(args.library, version)


if __name__ == "__main__":
    main()
