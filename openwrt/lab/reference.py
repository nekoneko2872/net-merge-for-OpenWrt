"""Private lab only. Serve synthetic reference data and identify the egress."""
import sys
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer

DOWNLOAD = bytes(8 << 20)  # immutable payload shared by concurrent lab requests

class Handler(BaseHTTPRequestHandler):
    protocol_version = "HTTP/1.1"
    disable_nagle_algorithm = True

    def log_message(self, *_):
        pass

    def do_GET(self):
        body = DOWNLOAD if self.path.startswith('/__down') else sys.argv[1].encode()
        self.send_response(200)
        self.send_header('Content-Length', str(len(body)))
        self.end_headers()
        self.wfile.write(body)

    def do_POST(self):
        left = int(self.headers["Content-Length"])
        while left > 0:
            part = self.rfile.read(min(left, 65536))
            if not part:
                return
            left -= len(part)
        self.send_response(204)
        self.end_headers()

ThreadingHTTPServer.request_queue_size = 128
ThreadingHTTPServer((sys.argv[2] if len(sys.argv)>2 else "198.18.0.1", int(sys.argv[3]) if len(sys.argv)>3 else 8080), Handler).serve_forever()
