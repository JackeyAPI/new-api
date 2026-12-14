"""Offline 10x compression test. Requires ~1 GiB scratch space. No cloud I/O."""
import base64
from email.message import Message
import gzip
import hashlib
from http.client import HTTPSConnection
from io import BytesIO
import json
from pathlib import Path
import random
import tempfile
import time
from unittest.mock import patch

import index as app
import store

N = 3_350_000


def generate(path):
    rng = random.Random(0)
    suffix = app.compact(dict(group=app.GROUP, type=2, quota=10, created_at=app.START,
                              other=json.dumps({'data': ['sample-abcde'] * 72})))[1:] + b'\n'
    with gzip.GzipFile(filename=str(path), mode='wb', compresslevel=1, mtime=0) as archive:
        for offset in range(0, N, 1000):
            archive.write(b''.join(
                b'{"id":' + str(88888888-i).encode() + b',"random":"' +
                base64.b64encode(rng.randbytes(130)) + b'",' + suffix
                for i in range(offset, offset+1000)))
        archive.write(app.compact(dict(success=True, data=dict(count=N))) + b'\n')
        return archive.tell()


class Reply:
    def __init__(self, path=None, status=200, data=b''):
        self.stream = path.open('rb') if path else BytesIO(data)
        self.status = status
        self.headers = Message()
        self.headers['Content-Type'] = 'application/x-ndjson'
        self.headers['Content-Length'] = str(path.stat().st_size if path else len(data))
        self.headers['Content-Encoding'] = 'gzip'

    def __enter__(self):
        return self

    def __exit__(self, *args):
        self.stream.close()

    def getheader(self, key, default=None):
        return self.headers.get(key, default)

    def read(self, count):
        assert 0 <= count <= 262144
        return self.stream.read(count)


class Sink:
    def __init__(self):
        self.header = True
        self.md5 = hashlib.md5(usedforsecurity=False)
        self.sha = hashlib.sha256()
        self.count = 0

    def sendall(self, data):
        if self.header:
            self.header = False
            return
        self.md5.update(data)
        self.sha.update(data)
        self.count += len(data)

    def close(self):
        pass


class Offline(HTTPSConnection):
    def connect(self):
        self.sock = Sink()

    def request(self, method, path, body=None, headers=None):
        if path.startswith('/api/log/export?'):
            self.reply = Reply(fixture)
        elif path.endswith('.ndjson.gz') and method == 'PUT':
            super().request(method, path, body, headers)
            assert headers['content-md5'] == base64.b64encode(self.sock.md5.digest()).decode()
            assert int(headers['content-length']) == self.sock.count == fixture.stat().st_size
            type(self).sent = self.sock.sha.hexdigest()
            self.reply = Reply()
        elif path.endswith('.ndjson.gz') and method == 'GET':
            self.reply = Reply(fixture)
        elif path.endswith('.complete.json') and method == 'GET':
            self.reply = Reply(status=404, data=b'<Error><Code>NoSuchKey</Code></Error>')
        elif path.endswith('.complete.json') and method == 'PUT':
            assert json.loads(body)['sha256'] == self.sent
            self.reply = Reply()
        else:
            raise AssertionError('unexpected offline operation')

    def getresponse(self):
        return self.reply


if __name__ == '__main__':
    client = store.Store('offline', 'fake', dict(access_key_id='fixture',
                                                access_key_secret='fake', security_token='dummy'))
    with tempfile.TemporaryDirectory() as temp, patch.object(app, 'AWS', Offline), \
         patch.object(store, 'HTTPSConnection', Offline), patch.object(app, 'token_from', return_value='dummy'):
        fixture = Path(temp) / 'large.gz'
        raw = generate(fixture)
        size = fixture.stat().st_size
        assert size <= app.MAX_ARCHIVE and raw >= 8 * size
        print('rows', N, 'raw', raw, 'gzip', size, 'ratio', round(raw / size, 3), flush=True)
        start = time.monotonic()
        result = app.backup_hour(client, app.START, start + 485)
        assert result['status'] == 'saved' and result['sha256'] == Offline.sent
        assert result['count'] == N and result['bytes'] == size
        print('PASS offline gzip, scope + row count, PUT MD5 and readback SHA-256, seconds',
              round(time.monotonic() - start, 3))
