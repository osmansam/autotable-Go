import base64
import importlib.util
import json
from pathlib import Path
import stat
import shutil
import subprocess
import tempfile
import unittest
from unittest.mock import patch

ROOT = Path(__file__).resolve().parents[1]
spec = importlib.util.spec_from_file_location("prepare_staging", ROOT / "scripts/prepare-staging.py")
module = importlib.util.module_from_spec(spec)
spec.loader.exec_module(module)

class StagingPreparationTests(unittest.TestCase):
    @unittest.skipUnless(shutil.which("docker"), "Docker Compose CLI is required")
    def test_separate_panel_origin_drives_cors_api_build_url_and_split_ingress(self):
        if subprocess.run(["docker", "compose", "version"], capture_output=True).returncode:
            self.skipTest("Docker Compose plugin is unavailable")
        with tempfile.TemporaryDirectory() as temporary:
            destination = Path(temporary) / "staging"
            panel = Path(temporary) / "panel"
            panel.mkdir(); (panel / "package.json").write_text("{}")
            git = lambda *args, **kwargs: "a" * 40 if kwargs.get("text") else b""
            with patch.object(module.subprocess, "check_output", side_effect=git):
                module.prepare(destination, "api.staging.example.test", panel, panel_hostname="panel.staging.example.test")
            config = json.loads((destination / "staging.json").read_text())
            self.assertEqual(config["corsWhitelist"], ["https://panel.staging.example.test"])
            self.assertEqual(config["panel"]["host"], "https://panel.staging.example.test")
            parsed = subprocess.run(["docker", "compose", "--env-file", str(destination / "compose.env"), "-f", str(ROOT / "deploy/staging/compose.yml"), "config", "--format", "json"], capture_output=True, text=True, timeout=20)
            self.assertEqual(parsed.returncode, 0, parsed.stderr)
            services = json.loads(parsed.stdout)["services"]
            self.assertEqual(services["api"]["environment"]["FRONTEND_URL"], "https://panel.staging.example.test")
            self.assertEqual(services["api"]["environment"]["BACKEND_BASE_URL"], "https://api.staging.example.test")
            self.assertEqual(services["panel"]["build"]["args"]["VITE_API_URL"], "https://api.staging.example.test/api/v1")
            self.assertEqual(services["panel"]["build"]["args"]["VITE_RUNTIME_APP_URL"], "https://panel.staging.example.test")
            self.assertEqual(services["edge"]["environment"]["STAGING_PANEL_HOSTNAME"], "panel.staging.example.test")
            template = next(v["source"] for v in services["edge"]["volumes"] if v["target"] == "/etc/nginx/templates/default.conf.template")
            self.assertEqual(Path(template), ROOT / "deploy/staging/edge-split.conf.template")

    def test_invalid_panel_hostname_does_not_create_bundle(self):
        with tempfile.TemporaryDirectory() as temporary:
            panel = Path(temporary) / "panel"
            panel.mkdir(); (panel / "package.json").write_text("{}")
            for hostname in ["https://panel.example.test", "panel.example.test;return 200", "panel.example.test\n"]:
                with self.subTest(hostname=hostname), self.assertRaises(ValueError):
                    module.prepare(Path(temporary) / "staging", "api.example.test", panel, panel_hostname=hostname)
            self.assertFalse((Path(temporary) / "staging").exists())

    def test_separate_keys_database_origins_and_private_files(self):
        with tempfile.TemporaryDirectory() as temporary:
            destination = Path(temporary) / "staging"
            panel=Path(temporary)/"panel"
            panel.mkdir();(panel/"package.json").write_text("{}")
            git=lambda *args,**kwargs: "a"*40 if kwargs.get("text") else b""
            with patch.object(module.subprocess,"check_output",side_effect=git):
                module.prepare(destination, "staging.example.test", panel)
            values = dict((key, json.loads(value)) for key, value in (line.split("=",1) for line in (destination/"api.env").read_text().splitlines()))
            self.assertEqual(values["NODE_ENV"], "production")
            self.assertTrue(values["COLLECTION_NAME"].startswith("autotable_staging_"))
            self.assertNotEqual(values["JWT_SECRET"], values["TENANT_JWT_SECRET"])
            self.assertEqual(len(base64.b64decode(values["MANAGEMENT_MFA_ENCRYPTION_KEY"])),32)
            self.assertEqual(values["MANAGEMENT_SSO_ENCRYPTION_KEY"], "")
            self.assertEqual(values["COLLABORATION_INVITATIONS_ENABLED"], "false")
            config=json.loads((destination/"staging.json").read_text())
            self.assertEqual(config["corsWhitelist"],["https://staging.example.test"])
            self.assertEqual(config["redis"]["host"],"redis")
            self.assertEqual(stat.S_IMODE(destination.stat().st_mode),0o700)
            self.assertEqual(stat.S_IMODE((destination/"api.env").stat().st_mode),0o600)
            self.assertEqual(stat.S_IMODE((destination/"staging.json").stat().st_mode),0o644)
            self.assertFalse(json.loads((destination/"manifest.json").read_text())["deployed"])
            with self.assertRaises(ValueError):
                module.prepare(destination,"staging.example.test",panel)
    def test_private_bundle_is_excluded_from_git_and_docker_context(self):
        self.assertIn(".staging/", (ROOT/".gitignore").read_text().splitlines())
        self.assertIn(".staging", (ROOT/".dockerignore").read_text().splitlines())

    @unittest.skipUnless(shutil.which("docker"), "Docker Compose CLI is required")
    def test_published_edge_has_ingress_while_services_stay_private(self):
        probe = subprocess.run(["docker", "compose", "version"], capture_output=True)
        if probe.returncode:
            self.skipTest("Docker Compose plugin is unavailable")
        with tempfile.TemporaryDirectory() as temporary:
            destination = Path(temporary) / "staging"
            panel = Path(temporary) / "panel"
            panel.mkdir(); (panel / "package.json").write_text("{}")
            git = lambda *args, **kwargs: "a" * 40 if kwargs.get("text") else b""
            with patch.object(module.subprocess, "check_output", side_effect=git):
                module.prepare(destination, "staging.example.test", panel)
            parsed = subprocess.run(["docker", "compose", "--env-file", str(destination / "compose.env"), "-f", str(ROOT / "deploy/staging/compose.yml"), "config", "--format", "json"], capture_output=True, text=True, timeout=20)
            self.assertEqual(parsed.returncode, 0, parsed.stderr)
            config = json.loads(parsed.stdout)
            edge = config["services"]["edge"]
            self.assertTrue(edge["ports"])
            self.assertTrue(any(not config["networks"][name].get("internal", False) for name in edge["networks"]), "An edge attached only to internal networks cannot publish its listener")
            self.assertTrue(config["networks"]["private"]["internal"])
            for service in ("redis", "panel", "csp-reports"):
                self.assertEqual(set(config["services"][service]["networks"]), {"private"})
            self.assertTrue(all(port["host_ip"] == "127.0.0.1" for port in edge["ports"]))
            for service in ("api", "redis", "panel", "edge", "csp-reports"):
                logging = config["services"][service].get("logging", {})
                self.assertEqual(logging.get("driver"), "json-file", service)
                self.assertEqual(logging.get("options"), {"max-size": "5m", "max-file": "2"}, service)

    def test_invalid_hostname_never_creates_files(self):
        with tempfile.TemporaryDirectory() as temporary:
            for hostname in ["https://example.test","example.test:8443","example.test/path","localhost","a..test","a.test\nsecret"]:
                with self.subTest(hostname=hostname),self.assertRaises(ValueError):
                    module.prepare(Path(temporary)/"staging",hostname,ROOT)
            self.assertEqual(list(Path(temporary).iterdir()),[])

if __name__=="__main__":
    unittest.main()
