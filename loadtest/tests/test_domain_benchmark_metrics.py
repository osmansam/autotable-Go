import http.server
import pathlib
import sys
import threading
import time
import unittest

sys.path.insert(0,str(pathlib.Path(__file__).resolve().parents[2]/'scripts'))
from domain_benchmark_metrics import measure_public_get, summarize_samples

class DomainBenchmarkMetricsTest(unittest.TestCase):
 def test_separate_first_byte_and_body_completion(self):
  rows=[{'ms':100,'ttfbMs':10,'status':200,'bytes':1},{'ms':300,'ttfbMs':30,'status':200,'bytes':1}]
  summary=summarize_samples(rows)
  self.assertEqual(summary['p95'],300)
  self.assertEqual(summary['ttfb']['p95'],30)
 def test_measures_headers_before_delayed_body(self):
  class Handler(http.server.BaseHTTPRequestHandler):
   def log_message(self,*_):pass
   def do_GET(self):
    self.send_response(200);self.send_header('Content-Length','2');self.end_headers();self.wfile.flush();time.sleep(.04);self.wfile.write(b'{}')
  server=http.server.ThreadingHTTPServer(('127.0.0.1',0),Handler)
  thread=threading.Thread(target=server.serve_forever,daemon=True);thread.start()
  try:
   sample=measure_public_get(f'http://127.0.0.1:{server.server_port}/collection','customer.example.test')
   self.assertEqual(sample['status'],200)
   self.assertLess(sample['ttfbMs']+20,sample['ms'])
  finally:server.shutdown();server.server_close();thread.join(timeout=2)
 def test_rejects_non_owned_origin(self):
  with self.assertRaises(ValueError):measure_public_get('http://remote.example.test/collection','customer.example.test')

if __name__=='__main__':unittest.main()
