"""Read-only loopback timing helpers shared by the legacy acceptance benchmark."""
import math
import time
import urllib.error
import urllib.parse
import urllib.request

class _NoRedirect(urllib.request.HTTPRedirectHandler):
    def redirect_request(self, *_args, **_kwargs):
        return None

def measure_public_get(url, hostname):
    parsed = urllib.parse.urlsplit(url)
    if parsed.scheme != "http" or parsed.hostname != "127.0.0.1" or parsed.port is None or parsed.username or parsed.password or parsed.fragment:
        raise ValueError("explicit owned loopback origin required")
    start = time.perf_counter()
    opener = urllib.request.build_opener(urllib.request.ProxyHandler({}), _NoRedirect())
    try:
        with opener.open(urllib.request.Request(url, headers={"Host": hostname}), timeout=10) as response:
            ttfb = (time.perf_counter()-start)*1000
            data = response.read()
            return {"ms": (time.perf_counter()-start)*1000, "ttfbMs": ttfb, "status": response.status, "bytes": len(data)}
    except urllib.error.HTTPError as error:
        elapsed = (time.perf_counter()-start)*1000
        error.close()
        return {"ms": elapsed, "ttfbMs": elapsed, "status": error.code, "bytes": 0}
    except OSError:
        elapsed = (time.perf_counter()-start)*1000
        return {"ms": elapsed, "ttfbMs": elapsed, "status": 0, "bytes": 0}

def summarize_samples(rows):
    def percentiles(values):
        ordered = sorted(values)
        def percentile(value):
            return ordered[max(0,math.ceil(len(ordered)*value)-1)] if ordered else 0
        return {"p50": percentile(.5), "p95": percentile(.95), "p99": percentile(.99)}
    return {"requests": len(rows), "errors": sum(row["status"] != 200 for row in rows),
            **percentiles([row["ms"] for row in rows]), "ttfb": percentiles([row["ttfbMs"] for row in rows])}
