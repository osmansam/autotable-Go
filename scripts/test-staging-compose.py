#!/usr/bin/env python3
"""Run the exact staging Compose services against disposable local infrastructure."""
import argparse
import hashlib
import http.client
from http.cookies import SimpleCookie
import importlib.util
import io
import json
import os
from pathlib import Path
import secrets
import shutil
import socket
import ssl
import subprocess
import sys
import time
import zipfile

ROOT = Path(__file__).resolve().parents[1]
COMPOSE = ROOT / "deploy/staging/compose.yml"
LABEL = "io.autotable.compose-probe"


def load_env(path):
    return {k: json.loads(v).replace("$$", "$") for k, v in (line.split("=", 1) for line in path.read_text().splitlines())}


def save_env(path, values):
    path.write_text("".join(f"{key}={json.dumps(value).replace('$', '$$')}\n" for key, value in values.items()))
    path.chmod(0o600)


def workbook():
    # Valid uncompressed OOXML, not padding: every cell stays below Excel's limit.
    rows = ['<row r="1"><c r="A1" t="inlineStr"><is><t>Description</t></is></c></row>']
    for index in range(2, 202):
        text = f"compose probe row {index} " + "x" * 16000
        rows.append(f'<row r="{index}"><c r="A{index}" t="inlineStr"><is><t>{text}</t></is></c></row>')
    content = {
        '[Content_Types].xml': '<Types xmlns="http://schemas.openxmlformats.org/package/2006/content-types"><Default Extension="rels" ContentType="application/vnd.openxmlformats-package.relationships+xml"/><Default Extension="xml" ContentType="application/xml"/><Override PartName="/xl/workbook.xml" ContentType="application/vnd.openxmlformats-officedocument.spreadsheetml.sheet.main+xml"/><Override PartName="/xl/worksheets/sheet1.xml" ContentType="application/vnd.openxmlformats-officedocument.spreadsheetml.worksheet+xml"/></Types>',
        '_rels/.rels': '<Relationships xmlns="http://schemas.openxmlformats.org/package/2006/relationships"><Relationship Id="rId1" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/officeDocument" Target="xl/workbook.xml"/></Relationships>',
        'xl/workbook.xml': '<workbook xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main" xmlns:r="http://schemas.openxmlformats.org/officeDocument/2006/relationships"><sheets><sheet name="Probe" sheetId="1" r:id="rId1"/></sheets></workbook>',
        'xl/_rels/workbook.xml.rels': '<Relationships xmlns="http://schemas.openxmlformats.org/package/2006/relationships"><Relationship Id="rId1" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/worksheet" Target="worksheets/sheet1.xml"/></Relationships>',
        'xl/worksheets/sheet1.xml': '<worksheet xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main"><sheetData>' + ''.join(rows) + '</sheetData></worksheet>',
    }
    result = io.BytesIO()
    with zipfile.ZipFile(result, 'w', compression=zipfile.ZIP_STORED) as archive:
        for name, text in content.items():
            archive.writestr(name, text)
    return result.getvalue()


class Probe:
    def __init__(self, panel, split_hosts=False):
        self.panel = panel.resolve()
        self.split_hosts = split_hosts
        self.nonce = secrets.token_hex(8)
        self.project = "autotable-compose-probe-" + self.nonce
        self.directory = ROOT / ".staging" / self.project
        self.report_path = ROOT / "build" / "staging-compose" / (self.project + ".json")
        self.report_path.parent.mkdir(parents=True, exist_ok=True)
        self.report = {"project": self.project, "composeSHA256": hashlib.sha256(COMPOSE.read_bytes()).hexdigest(), "checks": [], "images": {}, "cleanup": False, "hosted": False, "ssoEnabled": False}
        self.report['splitHosts'] = split_hosts
        self.mongo = None
        self.compose_created = False
        self.env = {key: value for key, value in os.environ.items() if not key.startswith(('COMPOSE_', 'STAGING_'))}
        self.cookies = SimpleCookie()

    def command(self, args, timeout=60, log=None, input=None, check=True):
        if log:
            path = self.directory / log
            with path.open('wb') as target:
                path.chmod(0o600)
                result = subprocess.run(args, cwd=ROOT, env=self.env, input=input, stdout=target, stderr=subprocess.STDOUT, timeout=timeout)
        else:
            result = subprocess.run(args, cwd=ROOT, env=self.env, input=input, capture_output=True, timeout=timeout)
        if check and result.returncode:
            raise RuntimeError(f"{args[0]} {args[1] if len(args)>1 else ''} exited {result.returncode}; see private probe diagnostics")
        return result

    def compose(self, *args, **kwargs):
        return self.command(['docker', 'compose', '--project-name', self.project, '--env-file', str(self.directory / 'compose.env'), '-f', str(COMPOSE), *args], **kwargs)

    def docker(self, *args, **kwargs):
        return self.command(['docker', *args], **kwargs)

    def record(self, message):
        self.report['checks'].append(message)
        self.report_path.write_text(json.dumps(self.report, indent=2) + '\n')
        self.report_path.chmod(0o600)
        print(message, flush=True)

    def wait(self, check, description, seconds=120):
        deadline = time.monotonic() + seconds
        while time.monotonic() < deadline:
            if check():
                return
            time.sleep(1)
        raise RuntimeError(description + ' timed out')

    def service(self, name):
        result = self.compose('ps', '-a', '-q', name)
        identity = result.stdout.decode().strip()
        if not identity:
            raise RuntimeError('Missing service: ' + name)
        return identity

    def inspect(self, container):
        return json.loads(self.docker('inspect', container).stdout)[0]

    def mongo_eval(self, script, check=True):
        return self.docker('exec', self.mongo, 'mongosh', '--quiet', '--eval', script, timeout=20, check=check)

    def healthy(self, service):
        info = self.inspect(self.service(service))
        return info['State'].get('Health', {}).get('Status') == 'healthy'

    def request(self, path, payload=None, method=None, body=None, content_type=None, origin=None, extra_headers=None):
        host = self.hostname if path.startswith('/api/') or path in ('/health', '/ready') else self.panel_hostname
        connection = http.client.HTTPSConnection(host, 443, context=self.tls_context, timeout=20)
        connection._create_connection = lambda address, timeout=None, source_address=None: socket.create_connection(('127.0.0.1', self.port), timeout, source_address)
        headers = {'Origin': origin or 'https://' + self.panel_hostname, 'Host': host, **(extra_headers or {})}
        if self.cookies and host == self.hostname:
            headers['Cookie'] = '; '.join(f'{name}={value.value}' for name, value in self.cookies.items())
        if payload is not None:
            body = json.dumps(payload).encode()
            content_type = 'application/json'
        if body is not None:
            headers['Content-Type'] = content_type or 'application/octet-stream'
        try:
            connection.request(method or ('POST' if body is not None else 'GET'), path, body, headers)
            response = connection.getresponse()
            response_headers = response.getheaders()
            raw = response.read()
            status = response.status
            for key, value in response_headers:
                if key.lower() != 'set-cookie':
                    continue
                cookie = SimpleCookie(value)
                for name, morsel in cookie.items():
                    if morsel.value and morsel['max-age'] not in ('-1', '0'):
                        if 'tenant_' in name or 'mgmt_' in name:
                            assert morsel['secure'] and morsel['httponly'] and morsel['path'] == '/'
                            assert not morsel['domain']
                        self.cookies[name] = morsel.value
                    elif name in self.cookies:
                        del self.cookies[name]
            try:
                data = json.loads(raw)
            except (json.JSONDecodeError, UnicodeDecodeError):
                data = None
            return status, data, raw, response_headers
        finally:
            connection.close()

    def expect(self, path, status, **kwargs):
        actual, data, raw, headers = self.request(path, **kwargs)
        if actual != status:
            # Preserve synthetic diagnostics privately, never print cookies/codes.
            (self.directory / 'last-http.json').write_text(json.dumps({'path': path, 'status': actual, 'body': data}, indent=2))
            (self.directory / 'last-http.json').chmod(0o600)
            raise AssertionError(f'{path}: HTTP {actual}, expected {status}')
        return data, raw, headers

    def otp(self, secret):
        result = self.command([str(self.directory / 'otp')], input=(secret + '\n').encode())
        return result.stdout.decode().strip()

    def prepare(self):
        spec = importlib.util.spec_from_file_location('prepare_staging', ROOT / 'scripts/prepare-staging.py')
        module = importlib.util.module_from_spec(spec); spec.loader.exec_module(module)
        self.hostname = 'api.compose.autotable.test' if self.split_hosts else 'compose.autotable.test'
        self.panel_hostname = 'panel.compose.autotable.test' if self.split_hosts else self.hostname
        module.prepare(self.directory, self.hostname, self.panel, panel_hostname=self.panel_hostname)
        self.compose_values = load_env(self.directory / 'compose.env')
        self.compose_values.update(STAGING_PROJECT_NAME=self.project, STAGING_HTTPS_PORT='0')
        save_env(self.directory / 'compose.env', self.compose_values)
        self.api_values = load_env(self.directory / 'api.env')
        self.database = self.api_values['COLLECTION_NAME']
        self.api_values.update(MONGO_URI_BASE='mongodb://mongo:27017/', MONGO_URI_SUFFIX='?replicaSet=compose-probe')
        save_env(self.directory / 'api.env', self.api_values)
        client = self.directory / 'docker-client'; client.mkdir(mode=0o700)
        (client / 'config.json').write_text(json.dumps({'auths': {'https://index.docker.io/v1/': {}}, 'cliPluginsExtraDirs': [str(Path.home() / '.docker/cli-plugins')]}))
        (client / 'config.json').chmod(0o600)
        endpoint = self.command(['docker', 'context', 'inspect', '--format', '{{.Endpoints.docker.Host}}']).stdout.decode().strip()
        if not endpoint.startswith('unix://'):
            raise RuntimeError('This probe requires an explicit local Docker socket')
        self.env.pop('DOCKER_CONTEXT', None)
        self.env.update(DOCKER_CONFIG=str(client), DOCKER_HOST=endpoint)
        names = ','.join('DNS:' + name for name in sorted({self.hostname, self.panel_hostname}))
        self.command(['openssl', 'req', '-x509', '-newkey', 'rsa:2048', '-nodes', '-sha256', '-days', '1', '-keyout', str(self.directory / 'tls.key'), '-out', str(self.directory / 'tls.crt'), '-subj', '/CN=' + self.hostname, '-addext', 'subjectAltName=' + names], log='tls.log')
        (self.directory / 'tls.key').chmod(0o600)
        (self.directory / 'otp.go').write_text('''package main
import("bufio";"fmt";"os";"strings";"time";"github.com/pquerna/otp/totp")
func main(){s,_:=bufio.NewReader(os.Stdin).ReadString('\\n');v,e:=totp.GenerateCode(strings.TrimSpace(s),time.Now());if e!=nil{os.Exit(1)};fmt.Print(v)}
''')
        self.env.setdefault('GOCACHE', '/private/tmp/autotable-sso-go-cache')
        self.env.pop('GOOS', None); self.env.pop('GOARCH', None)
        self.command(['go', 'build', '-o', str(self.directory / 'otp'), str(self.directory / 'otp.go')], timeout=120, log='otp-build.log')
        self.model = json.loads(self.compose('config', '--format', 'json').stdout)
        assert self.model['name'] == self.project
        assert self.model['services']['api']['environment']['COLLECTION_NAME'] == self.database
        assert self.model['services']['api']['environment']['MONGO_URI_BASE'] == 'mongodb://mongo:27017/'
        assert all(port['host_ip'] == '127.0.0.1' for port in self.model['services']['edge']['ports'])
        assert set(self.model['services']) == {'api', 'redis', 'panel', 'edge', 'csp-reports'}
        assert all(self.api_values[name] == '' for name in ['MANAGEMENT_SSO_ENCRYPTION_KEY', 'MANAGEMENT_SSO_CALLBACK_URL', 'MANAGEMENT_SSO_PANEL_URL', 'MANAGEMENT_SSO_ALLOWED_HOSTS'])
        self.record('Prepared fresh staging files; SSO disabled; exact five-service Compose model validated.')

    def start(self):
        self.record('Building the exact Compose image definitions.')
        self.compose('build', timeout=900, log='compose-build.log')
        self.compose_created = True
        self.compose('create', timeout=90, log='compose-create.log')
        outbound = self.model['networks']['outbound']['name']
        name = self.project + '-mongo'
        result = self.docker('run', '-d', '--pull=never', '--name', name, '--hostname', 'mongo', '--label', f'{LABEL}={self.nonce}', '--network', outbound, '--network-alias', 'mongo', '--tmpfs', '/data/db:rw,size=1g', 'mongo:7', 'mongod', '--bind_ip_all', '--replSet', 'compose-probe', '--wiredTigerCacheSizeGB', '0.25')
        self.mongo = result.stdout.decode().strip()
        self.wait(lambda: self.mongo_eval('if(!db.adminCommand({ping:1}).ok)quit(1)', check=False).returncode == 0, 'Mongo startup')
        self.mongo_eval('rs.initiate({_id:"compose-probe",members:[{_id:0,host:"mongo:27017"}]})')
        self.wait(lambda: self.mongo_eval('if(!db.hello().isWritablePrimary)quit(1)', check=False).returncode == 0, 'Mongo primary')
        self.compose('up', '-d', '--no-build', timeout=180, log='compose-up.log')
        self.wait(lambda: self.healthy('api') and self.healthy('redis'), 'API/Redis health')
        info = self.inspect(self.service('edge'))
        bindings = info['NetworkSettings']['Ports']['443/tcp']
        assert len(bindings) == 1 and bindings[0]['HostIp'] == '127.0.0.1'
        self.port = int(bindings[0]['HostPort'])
        self.tls_context = ssl.create_default_context(cafile=str(self.directory / 'tls.crt'))
        for service in self.model['services']:
            state = self.inspect(self.service(service))
            assert state['State']['Running']
            assert state['Config']['Labels']['com.docker.compose.project'] == self.project
            assert state['HostConfig']['LogConfig'] == {'Type': 'json-file', 'Config': {'max-file': '2', 'max-size': '5m'}}
            if service != 'edge':
                assert not any(state['NetworkSettings']['Ports'].values()), service
            self.report['images'][service] = state['Image']
        for service in ['edge', 'panel']:
            self.compose('exec', '-T', service, 'nginx', '-t')
        def tls_ready():
            try:
                return self.request('/login')[0] == 200
            except (OSError, ssl.SSLError, http.client.HTTPException):
                return False
        self.wait(tls_ready, 'Rendered HTTPS edge listener', seconds=30)
        self.record('All five normal-entrypoint services run; API/Redis healthy; only edge publishes loopback; log limits verified.')

    def exercise(self):
        data, html, headers = self.expect('/login', 200)
        assert b'<html' in html.lower()
        hsts = [value for key, value in headers if key.lower() == 'strict-transport-security']
        assert hsts == ['max-age=86400']
        self.expect('/csp-report', 204, payload={'csp-report': {'effective-directive': 'script-src', 'disposition': 'report', 'status-code': 200}})
        assert self.inspect(self.service('api'))['Config']['Entrypoint'] == ['/app/server']
        api = '/api/v1/tenant/auth'
        if self.split_hosts:
            self.expect('/ready', 200)
            status, _, _, cors = self.request(api + '/login', method='OPTIONS', extra_headers={'Access-Control-Request-Method': 'POST', 'Access-Control-Request-Headers': 'content-type'})
            assert status == 204
            assert ('Access-Control-Allow-Origin', 'https://' + self.panel_hostname) in cors
            assert ('Access-Control-Allow-Credentials', 'true') in cors
            _, _, _, denied = self.request(api + '/login', method='OPTIONS', origin='https://untrusted.example.test', extra_headers={'Access-Control-Request-Method': 'POST'})
            assert not any(key.lower() == 'access-control-allow-origin' for key, _ in denied)
        self.expect(api + '/sso/start', 503, payload={'tenantSlug': 'compose-owner'})
        self.password = secrets.token_urlsafe(24)
        self.email = 'owner@compose-probe.test'
        data, _, _ = self.expect(api + '/register', 201, payload={'email': self.email, 'password': self.password, 'name': 'Compose Owner', 'tenantName': 'Compose Probe', 'tenantSlug': 'compose-owner'})
        self.expect(api + '/session', 200)
        denied, _, _ = self.expect(api + '/mfa/enroll', 403, payload={'password': self.password})
        assert denied['data']['code'] == 'plan_upgrade_required'
        self.mongo_eval(f'if(db.getSiblingDB({json.dumps(self.database)}).tenants.updateOne({{slug:"compose-owner"}},{{$set:{{plan:"enterprise"}}}}).matchedCount!==1)quit(1)')
        enrollment, _, _ = self.expect(api + '/mfa/enroll', 200, payload={'password': self.password})
        self.secret = enrollment['data']['secret']
        confirmed, _, _ = self.expect(api + '/mfa/confirm', 200, payload={'enrollmentId': enrollment['data']['id'], 'code': self.otp(self.secret)})
        self.enrolled_step = int(time.time()) // 30
        self.codes = confirmed['data']['recoveryCodes']; assert len(self.codes) == 10
        self.expect(api + '/logout', 200, payload={})
        challenge, _, _ = self.expect(api + '/login', 401, payload={'email': self.email, 'password': self.password})
        assert challenge['data']['code'] == 'mfa_required'
        self.expect(api + '/login', 200, payload={'email': self.email, 'password': self.password, 'mfaCode': self.codes[0]})
        self.expect(api + '/refresh', 200, payload={})
        self.expect(api + '/me', 200)
        created, _, _ = self.expect('/api/v1/tenant/projects/', 201, payload={'name': 'Compose Inventory', 'slug': 'inventory'})
        self.project_id = created['data']['project']['id']
        self.expect(api + '/security-policy', 200, method='PUT', payload={'mfaMode': 'all', 'version': 0, 'password': self.password, 'code': self.codes[1]})
        history, _, _ = self.expect(api + '/security-policy/history', 200); assert len(history['data']['items']) == 1
        self.expect(api + '/switch-project', 200, payload={'projectId': self.project_id})
        file = workbook(); assert len(file) > 1024 * 1024
        boundary = 'compose-probe-upload'
        body = (f'--{boundary}\r\nContent-Disposition: form-data; name="schemaName"\r\n\r\ncomposeprobe\r\n--{boundary}\r\nContent-Disposition: form-data; name="file"; filename="composeprobe.xlsx"\r\nContent-Type: application/vnd.openxmlformats-officedocument.spreadsheetml.sheet\r\n\r\n').encode() + file + f'\r\n--{boundary}--\r\n'.encode()
        imported, _, _ = self.expect('/api/v1/compose-owner/inventory/excel/upload', 201, method='POST', body=body, content_type='multipart/form-data; boundary=' + boundary)
        assert imported['data']['rowsInserted'] == 200
        self.report['workbookBytes'] = len(file)
        self.record('TLS/header/CSP, production MFA/recovery/refresh, project access, policy history and >1 MiB real Excel import passed.')

    def browser(self):
        if not self.split_hosts:
            return
        fixture = self.directory / 'browser.json'
        fixture.write_text(json.dumps({'panel': str(self.panel), 'api': self.hostname, 'host': self.panel_hostname, 'port': self.port, 'email': self.email, 'password': self.password, 'code': self.codes[2]})); fixture.chmod(0o600)
        script = self.directory / 'browser.mjs'
        script.write_text('''import {readFileSync} from 'node:fs';
import {createRequire} from 'node:module';
import assert from 'node:assert/strict';
const f=JSON.parse(readFileSync(process.argv[2],'utf8'));
const {chromium,expect}=createRequire(f.panel+'/package.json')('@playwright/test');
const browser=await chromium.launch({args:[`--host-resolver-rules=MAP ${f.host} 127.0.0.1:${f.port}, MAP ${f.api} 127.0.0.1:${f.port}`,'--no-proxy-server']});
try {
 const context=await browser.newContext({ignoreHTTPSErrors:true});
 const page=await context.newPage();
 const logins=[];
 page.on('request',r=>{if(r.url().includes('/tenant/auth/login'))logins.push(new URL(r.url()).hostname);});
 await page.goto('https://'+f.host+'/login');
 await page.getByLabel('Email').fill(f.email);
 await page.getByPlaceholder('Enter your password').fill(f.password);
 await page.getByRole('button',{name:'Login',exact:true}).click();
 await page.getByLabel('Authenticator or recovery code').fill(f.code);
 await page.getByRole('button',{name:'Login',exact:true}).click();
 await expect(page).toHaveURL(/\\/(projects|dashboard)/);
 assert(logins.length>=2 && logins.every(host=>host===f.api));
 for(const [path,method] of [['/session','GET'],['/me','GET'],['/refresh','POST']]) {
  const status=await page.evaluate(async({api,path,method})=>(await fetch('https://'+api+'/api/v1/tenant/auth'+path,{method,credentials:'include',headers:{'Content-Type':'application/json'},...(method==='POST'?{body:'{}'}:{})})).status,{api:f.api,path,method});
  assert.equal(status,200);
 }
 const cookies=await context.cookies();
 for(const name of ['__Host-tenant_access_token','__Host-tenant_refresh_token']) {
  const cookie=cookies.find(c=>c.name===name);
  assert(cookie && cookie.domain===f.api && cookie.path==='/' && cookie.secure && cookie.httpOnly && cookie.sameSite==='Lax');
 }
 assert(!(await context.cookies('https://'+f.host)).some(c=>c.name.includes('tenant_')));
 await page.reload();
 await expect(page).toHaveURL(/\\/(projects|dashboard)/);
 const logout=await page.evaluate(async api=>(await fetch('https://'+api+'/api/v1/tenant/auth/logout',{method:'POST',credentials:'include',headers:{'Content-Type':'application/json'},body:'{}'})).status,f.api);
 assert.equal(logout,200);
 console.log('Separate-host browser MFA, API CORS/cookies, refresh, reload and logout passed.');
} finally {await browser.close();}
''')
        self.command(['node', str(script), str(fixture)], timeout=120, log='browser.log')
        self.report['browserPassed'] = True
        self.record('Real Chromium passed separate-host panel MFA login, API-only host cookies, credentialed CORS, refresh, reload and logout.')

    def persistence(self):
        # Markers are confined to this project's named volumes and survive restart.
        self.compose('exec', '-T', 'api', '/bin/sh', '-ec', 'test "$(id -u)" = 10001; echo compose-probe > /app/temp/compose-probe; echo compose-probe > /app/logs/compose-probe')
        self.compose('restart', 'api', timeout=40)
        self.wait(lambda: self.healthy('api'), 'API restart')
        self.compose('exec', '-T', 'api', '/bin/sh', '-ec', 'test -s /app/temp/compose-probe; test -s /app/logs/compose-probe')
        self.expect('/api/v1/tenant/auth/me', 200)
        self.compose('stop', 'redis', timeout=30)
        result = self.compose('exec', '-T', 'api', 'wget', '-q', '-O', '/dev/null', 'http://127.0.0.1:4000/ready', check=False)
        assert result.returncode != 0, 'API readiness must reject unavailable Redis'
        self.compose('start', 'redis', timeout=30)
        self.wait(lambda: self.healthy('redis') and self.healthy('api') and self.compose('exec', '-T', 'api', 'wget', '-q', '-O', '/dev/null', 'http://127.0.0.1:4000/ready', check=False).returncode == 0, 'Redis recovery', seconds=90)
        self.record('Non-root named-volume writes persist; API restart retains authentication; Redis outage/recovery changes readiness correctly.')

    def restore(self):
        restored = self.database + '_restore'
        self.docker('exec', self.mongo, 'mongodump', '--quiet', '--db', self.database, '--archive=/tmp/compose-probe.archive', '--gzip', timeout=60)
        self.docker('exec', self.mongo, 'mongorestore', '--quiet', '--archive=/tmp/compose-probe.archive', '--gzip', '--nsFrom', self.database + '.*', '--nsTo', restored + '.*', timeout=60)
        self.mongo_eval(f'const a=db.getSiblingDB({json.dumps(self.database)}),b=db.getSiblingDB({json.dumps(restored)}); for(const n of ["users","tenant_memberships","auth_sessions"]) if(a.getCollection(n).countDocuments({{}})!==b.getCollection(n).countDocuments({{}}))quit(1)')
        self.api_values['COLLECTION_NAME'] = restored
        save_env(self.directory / 'api.env', self.api_values)
        self.compose('up', '-d', '--no-build', '--no-deps', '--force-recreate', 'api', timeout=60)
        self.wait(lambda: self.healthy('api'), 'Restored API')
        self.cookies = SimpleCookie()
        while int(time.time()) // 30 <= self.enrolled_step:
            time.sleep(0.5)
        self.expect('/api/v1/tenant/auth/login', 200, payload={'email': self.email, 'password': self.password, 'mfaCode': self.otp(self.secret)})
        history, _, _ = self.expect('/api/v1/tenant/auth/security-policy/history', 200)
        assert len(history['data']['items']) == 1
        self.record('A disposable logical database backup restored; production API reopened it and verified MFA with the same encryption key.')

    def callback_logs(self):
        code = 'compose-probe-code-' + self.nonce
        state = 'compose-probe-state-' + self.nonce
        self.compose('stop', 'api', timeout=30)
        statuses = []
        for path in ['/api/v1/tenant/auth/sso/callback', '/api/v1/compose-owner/inventory/auth/google/callback']:
            status, _, _, _ = self.request(path + '?code=' + code + '&state=' + state)
            assert status in (502, 504), 'Stopped API must produce a proxy-unavailable response'
            statuses.append(status)
        self.report['callbackFailureStatuses'] = statuses
        result = self.compose('logs', '--no-color', '--tail', '300')
        logs = result.stdout + result.stderr
        assert code.encode() not in logs and state.encode() not in logs, 'callback probe credentials reached service logs'
        self.compose('start', 'api', timeout=30)
        self.wait(lambda: self.healthy('api'), 'API recovery after callback failure probe')
        self.expect('/api/v1/tenant/auth/me', 200)
        self.record('Rendered SSO/Google callback locations redact upstream-failure credentials; API recovers afterward.')

    def cleanup(self):
        if not self.compose_created and not self.mongo:
            self.report['cleanup'] = True
            self.report_path.write_text(json.dumps(self.report, indent=2) + '\n'); self.report_path.chmod(0o600)
            shutil.rmtree(self.directory)
            return
        if self.compose_created:
            self.compose('stop', timeout=90, check=False)
        if self.mongo:
            state = self.inspect(self.mongo)
            assert state['Config']['Labels'].get(LABEL) == self.nonce
            self.docker('rm', '-f', self.mongo, check=False)
        if self.compose_created:
            self.compose('down', '--volumes', timeout=90, check=False)
        remaining = self.docker('ps', '-a', '-q', '--filter', 'label=com.docker.compose.project=' + self.project).stdout.strip()
        networks = self.docker('network', 'ls', '-q', '--filter', 'label=com.docker.compose.project=' + self.project).stdout.strip()
        volumes = self.docker('volume', 'ls', '-q', '--filter', 'label=com.docker.compose.project=' + self.project).stdout.strip()
        mongo = self.docker('ps', '-a', '-q', '--filter', f'label={LABEL}={self.nonce}').stdout.strip()
        self.report['cleanup'] = not any([remaining, networks, volumes, mongo])
        self.report_path.write_text(json.dumps(self.report, indent=2) + '\n'); self.report_path.chmod(0o600)
        if self.report['cleanup']:
            shutil.rmtree(self.directory)
        else:
            raise RuntimeError('Owned resources remain; inspect the unique project before retrying')


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('--panel', type=Path, default=ROOT.parent / 'tenantPanel')
    parser.add_argument('--split-hosts', action='store_true', help='Exercise separate same-site API/panel hosts and a real Chromium login')
    args = parser.parse_args()
    probe = Probe(args.panel, split_hosts=args.split_hosts)
    failed = False
    try:
        probe.prepare(); probe.start(); probe.exercise(); probe.browser(); probe.persistence(); probe.restore(); probe.callback_logs()
        probe.report['passed'] = True
    except Exception as error:
        failed = True; probe.report['passed'] = False; probe.report['error'] = str(error)
        if probe.compose_created:
            probe.compose('logs', '--no-color', '--tail', '150', log='failure-services.log', check=False)
            # Preserve only private task diagnostics; generated credentials are removed.
            diagnostic = probe.report_path.with_suffix('.private.log')
            diagnostic.write_bytes((probe.directory / 'failure-services.log').read_bytes()); diagnostic.chmod(0o600)
        print('Compose probe failed: ' + str(error), file=sys.stderr, flush=True)
    finally:
        if probe.directory.exists():
            probe.cleanup()
    if failed:
        return 1
    print('Exact staging Compose probe passed and cleaned up. Report: ' + str(probe.report_path), flush=True)
    return 0


if __name__ == '__main__':
    sys.exit(main())
