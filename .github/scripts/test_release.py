import json
import tempfile
import unittest
from pathlib import Path
from unittest.mock import patch

from publish_release import GitHub, local_assets, stage_notice_files
from release_metadata import NOTICE_FILES, PLUGIN_ID, ROOT, read_metadata, verify_checksum, verify_ldflags, write_checksum


class ReleaseMetadataTests(unittest.TestCase):
    def test_descriptor_identity_and_version(self):
        version, raw = read_metadata()
        descriptor = json.loads(raw)
        self.assertEqual(descriptor["plugin_id"], PLUGIN_ID)
        self.assertEqual(descriptor["plugin_version"], version)
        self.assertRegex(version, r"^(0|[1-9]\d*)\.(0|[1-9]\d*)\.(0|[1-9]\d*)$")
        self.assertEqual(set(descriptor["i18n"]["description"]), {"zh", "en", "zh-Hant", "ms"})

    def test_linker_flags_must_match_descriptor(self):
        version, _ = read_metadata()
        verify_ldflags(f"-s -w -X main.pluginVersion={version}", version)
        with self.assertRaises(ValueError):
            verify_ldflags("-s -w -X main.pluginVersion=9.9.9", version)

    def test_notice_files_are_present_and_distributed(self):
        version, _ = read_metadata()
        with tempfile.TemporaryDirectory() as temp:
            directory = Path(temp)
            for name in [f"{PLUGIN_ID}_{version}_{goos}_{goarch}.zip" for goos, goarch in __import__("release_metadata").TARGETS]:
                (directory / name).write_bytes(b"synthetic archive")
            (directory / f"{PLUGIN_ID}.omc.json").write_bytes(read_metadata()[1])
            stage_notice_files(directory)
            paths = local_assets(directory, version)
            for name in NOTICE_FILES:
                self.assertTrue((ROOT / name).is_file())
                self.assertEqual((directory / name).read_bytes(), (ROOT / name).read_bytes())
                self.assertIn(name, paths)
                self.assertTrue((directory / (name + ".sha256")).is_file())

    def test_publish_requires_matching_tag_commit(self):
        class FakeGitHub(GitHub):
            def __init__(self, commit):
                super().__init__("owner/repo")
                self.commit = commit

            def tag_commit(self, _tag):
                return self.commit

        sha = "a" * 40
        FakeGitHub(sha).verify_tag("v1.2.3", sha)
        with self.assertRaises(ValueError):
            FakeGitHub("b" * 40).verify_tag("v1.2.3", sha)

    def test_checksums_are_lf_and_existing_sidecars_are_verified(self):
        with tempfile.TemporaryDirectory() as temp:
            path = Path(temp) / "asset.bin"
            path.write_bytes(b"synthetic")
            write_checksum(path)
            sidecar = path.with_name(path.name + ".sha256")
            self.assertNotIn(b"\r\n", sidecar.read_bytes())
            verify_checksum(path)
            sidecar.write_bytes(b"0" * 64 + b"  asset.bin\n")
            with self.assertRaises(ValueError):
                verify_checksum(path)

    def test_workflow_binds_release_and_runs_windows_smoke(self):
        workflow = (ROOT / ".github/workflows/build.yml").read_text(encoding="utf-8")
        self.assertIn("--expected-sha", workflow)
        self.assertIn("windows-smoke:", workflow)
        self.assertIn("needs: [build, windows-smoke]", workflow)
        self.assertIn("concurrency:", workflow)
        self.assertIn("${{ github.workflow }}-${{ github.sha }}", workflow)
        self.assertIn("cancel-in-progress: true", workflow)


if __name__ == "__main__":
    unittest.main()
