"""Exercise the offline staging preflight with real files, OpenSSL and Compose."""
import importlib.util
import json
import os
from pathlib import Path
import shutil
import subprocess
import sys
import tempfile
import unittest
from unittest.mock import patch

ROOT = Path(__file__).resolve().parents[1]
SCRIPT = ROOT / "scripts/check-staging.py"
spec = importlib.util.spec_from_file_location("prepare_staging", ROOT / "scripts/prepare-staging.py")
prepare = importlib.util.module_from_spec(spec)
spec.loader.exec_module(prepare)


@unittest.skipUnless(shutil.which("openssl") and shutil.which("docker"), "OpenSSL and Docker Compose CLI required")
class StagingPreflightTests(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        if subprocess.run(["docker", "compose", "version"], capture_output=True).returncode:
            raise unittest.SkipTest("Docker Compose plugin unavailable")
        cls.certificates = tempfile.TemporaryDirectory()
        cls.ca = Path(cls.certificates.name)
        cls.panel = cls.ca / "panel"
        cls.panel.mkdir()
        (cls.panel / "package.json").write_text("{}")
        def openssl(*args):
            subprocess.run(["openssl", *args], cwd=cls.ca, check=True, capture_output=True)
        openssl("req", "-x509", "-newkey", "rsa:2048", "-nodes", "-days", "90", "-keyout", "ca.key", "-out", "ca.crt", "-subj", "/CN=Disposable preflight test CA")
        openssl("req", "-newkey", "rsa:2048", "-nodes", "-keyout", "tls.key", "-out", "tls.csr", "-subj", "/CN=staging.autotable.tech")
        (cls.ca / "extensions").write_text("subjectAltName=DNS:staging.autotable.tech,DNS:panel-staging.autotable.tech\nextendedKeyUsage=serverAuth\n")
        openssl("x509", "-req", "-in", "tls.csr", "-CA", "ca.crt", "-CAkey", "ca.key", "-CAcreateserial", "-days", "60", "-extfile", "extensions", "-out", "tls.crt")
        openssl("x509", "-req", "-in", "tls.csr", "-CA", "ca.crt", "-CAkey", "ca.key", "-days", "7", "-extfile", "extensions", "-out", "expiring.crt")
        (cls.ca / "api-only-extensions").write_text("subjectAltName=DNS:staging.autotable.tech\nextendedKeyUsage=serverAuth\n")
        openssl("x509", "-req", "-in", "tls.csr", "-CA", "ca.crt", "-CAkey", "ca.key", "-days", "60", "-extfile", "api-only-extensions", "-out", "api-only.crt")

    @classmethod
    def tearDownClass(cls):
        cls.certificates.cleanup()

    def setUp(self):
        self.temporary = tempfile.TemporaryDirectory()
        self.addCleanup(self.temporary.cleanup)
        self.directory = Path(self.temporary.name) / "bundle"
        # Preparation records Git provenance; metadata is irrelevant to these
        # configuration checks and CI need not check out the sibling panel repo.
        def git_metadata(arguments, **kwargs):
            if arguments == ["git", "rev-parse", "HEAD"]:
                return "a" * 40
            if arguments == ["git", "status", "--porcelain"]:
                return b""
            raise AssertionError("Unexpected metadata command")
        with patch.object(prepare.subprocess, "check_output", side_effect=git_metadata):
            prepare.prepare(self.directory, "staging.autotable.tech", self.panel)
        self.edit_env("api.env", MONGO_URI_BASE="mongodb://operator:PRIVATE_URI_SENTINEL@mongo.staging.internal/", MONGO_URI_SUFFIX="?replicaSet=staging&tls=true&authSource=admin")
        self.edit_env("compose.env", STAGING_HTTPS_PORT="443")
        for name in ["tls.crt", "tls.key"]:
            shutil.copyfile(self.ca / name, self.directory / name)
        (self.directory / "tls.key").chmod(0o600)

    def edit_env(self, filename, **changes):
        path = self.directory / filename
        values = dict((key, json.loads(value)) for key, value in (line.split("=", 1) for line in path.read_text().splitlines()))
        values.update(changes)
        path.write_text("".join(f"{key}={json.dumps(value)}\n" for key, value in values.items()))

    def run_check(self, **extra_env):
        env = dict(os.environ, SSL_CERT_FILE=str(self.ca / "ca.crt"))
        env.update(extra_env)
        result = subprocess.run([sys.executable, str(SCRIPT), "--directory", str(self.directory), "--json"], capture_output=True, text=True, env=env, timeout=30)
        self.assertNotIn("PRIVATE_URI_SENTINEL", result.stdout + result.stderr)
        self.assertEqual(result.stderr, "")
        return result, json.loads(result.stdout)

    def test_good_configuration_passes_without_claiming_hosted_verification_or_writing_files(self):
        before = {p.name: (p.read_bytes(), p.stat().st_mtime_ns) for p in self.directory.iterdir()}
        result, report = self.run_check(COMPOSE_PROJECT_NAME="wrong-project", STAGING_HOSTNAME="wrong.invalid", STAGING_BIND_ADDRESS="0.0.0.0", REDIS_PASSWORD="wrong-inherited-password", DOCKER_HOST="unix:///nonexistent-preflight-daemon.sock", DOCKER_CONTEXT="")
        self.assertEqual(result.returncode, 0, report)
        self.assertTrue(report["configurationPassed"])
        self.assertFalse(report["hostedVerified"])
        self.assertFalse(report["ssoEnabled"])
        self.assertTrue(report["pendingHostedChecks"])
        after = {p.name: (p.read_bytes(), p.stat().st_mtime_ns) for p in self.directory.iterdir()}
        self.assertEqual(before, after)

    def assert_blocked(self, identifier):
        result, report = self.run_check()
        self.assertEqual(result.returncode, 1, report)
        self.assertFalse(report["configurationPassed"])
        self.assertIn(identifier, [row["id"] for row in report["checks"] if not row["passed"]])

    def test_generated_mongo_placeholder_blocks_startup(self):
        self.edit_env("api.env", MONGO_URI_BASE="REPLACE_WITH_STAGING_REPLICA_SET_URI/")
        self.assert_blocked("mongo")

    def split_bundle(self):
        self.edit_env("compose.env", STAGING_PANEL_HOSTNAME="panel-staging.autotable.tech", STAGING_PANEL_ORIGIN="https://panel-staging.autotable.tech", STAGING_API_URL="https://staging.autotable.tech/api/v1", STAGING_EDGE_TEMPLATE=str(ROOT / "deploy/staging/edge-split.conf.template"))
        self.edit_env("api.env", FRONTEND_URL="https://panel-staging.autotable.tech")
        path = self.directory / "staging.json"
        config = json.loads(path.read_text())
        config["panel"]["host"] = "https://panel-staging.autotable.tech"
        config["corsWhitelist"] = ["https://panel-staging.autotable.tech"]
        path.write_text(json.dumps(config))

    def test_separate_panel_and_api_origins_pass_with_matching_build_and_certificate(self):
        self.split_bundle()
        result, report = self.run_check()
        self.assertEqual(result.returncode, 0, report)
        self.assertFalse(report["hostedVerified"])

    def test_certificate_must_cover_panel_hostname_too(self):
        self.split_bundle()
        shutil.copyfile(self.ca / "api-only.crt", self.directory / "tls.crt")
        self.assert_blocked("tls")

    def test_wrong_panel_build_api_url_is_rejected(self):
        self.edit_env("compose.env", STAGING_API_URL="https://wrong.autotable.tech/api/v1")
        self.assert_blocked("compose")

    def test_mongo_requires_replica_set_and_verified_tls(self):
        for suffix in ["?tls=true", "?replicaSet=staging", "?replicaSet=staging&tls=true&tlsAllowInvalidCertificates=true", "?replicaSet=staging&tls=true&TLS=false"]:
            with self.subTest(suffix=suffix):
                self.edit_env("api.env", MONGO_URI_SUFFIX=suffix)
                self.assert_blocked("mongo")

    def test_production_database_name_is_rejected(self):
        self.edit_env("api.env", COLLECTION_NAME="autotable_production")
        self.assert_blocked("database")

    def test_managed_srv_uri_is_accepted_without_explicit_replica_set_or_tls_option(self):
        self.edit_env("api.env", MONGO_URI_BASE="mongodb+srv://operator:PRIVATE_URI_SENTINEL@cluster.staging.internal/", MONGO_URI_SUFFIX="?authSource=admin")
        result, report = self.run_check()
        self.assertEqual(result.returncode, 0, report)

    def test_reused_keys_block_configuration(self):
        self.edit_env("api.env", JWT_SECRET="reused-key-" * 5, TENANT_JWT_SECRET="reused-key-" * 5)
        self.assert_blocked("keys")

    def test_initial_trial_rejects_public_edge_binding(self):
        self.edit_env("compose.env", STAGING_BIND_ADDRESS="0.0.0.0")
        self.assert_blocked("compose")

    def test_world_readable_secrets_are_rejected(self):
        (self.directory / "api.env").chmod(0o644)
        self.assert_blocked("permissions")

    def test_wrong_hostname_and_mismatched_private_key_are_rejected(self):
        self.edit_env("compose.env", STAGING_HOSTNAME="other.autotable.tech")
        self.assert_blocked("tls")
        self.edit_env("compose.env", STAGING_HOSTNAME="staging.autotable.tech")
        shutil.copyfile(self.ca / "ca.key", self.directory / "tls.key")
        self.assert_blocked("tls")

    def test_untrusted_certificate_is_rejected(self):
        result, report = self.run_check(SSL_CERT_FILE=str(self.directory / "tls.crt"), SSL_CERT_DIR=str(self.directory / "no-trust"))
        self.assertEqual(result.returncode, 1)
        self.assertFalse(next(row["passed"] for row in report["checks"] if row["id"] == "tls"))

    def test_certificate_near_expiry_blocks_configuration(self):
        shutil.copyfile(self.ca / "expiring.crt", self.directory / "tls.crt")
        self.assert_blocked("tls")

    def test_missing_operator_tools_fail_without_a_traceback(self):
        result, report = self.run_check(PATH=str(self.directory / "no-tools"))
        self.assertEqual(result.returncode, 1)
        failed = [row["id"] for row in report["checks"] if not row["passed"]]
        self.assertIn("tls", failed)
        self.assertIn("compose", failed)

    def test_sso_cannot_be_enabled_during_initial_hosted_preflight(self):
        self.edit_env("api.env", MANAGEMENT_SSO_ALLOWED_HOSTS="identity.autotable.tech")
        self.assert_blocked("sso-disabled")

    def test_redis_mismatch_and_insecure_origins_are_rejected(self):
        self.edit_env("compose.env", STAGING_REDIS_PASSWORD="different-password")
        self.edit_env("api.env", FRONTEND_URL="http://staging.autotable.tech")
        result, report = self.run_check()
        self.assertEqual(result.returncode, 1)
        failed = [row["id"] for row in report["checks"] if not row["passed"]]
        self.assertIn("redis", failed)
        self.assertIn("origins", failed)

    def test_malformed_environment_does_not_expose_values_or_tracebacks(self):
        with (self.directory / "api.env").open("a") as target:
            target.write("JWT_SECRET=PRIVATE_URI_SENTINEL\n")
        self.assert_blocked("bundle")


if __name__ == "__main__":
    unittest.main()
