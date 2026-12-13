"""Opt-in offline stress, synthesizes 270,000 NDJSON entries at exactly 512 MiB."""
from contextlib import closing
from email.message import Message
from io import BytesIO
from unittest.mock import patch
import gzip,time,base64,hashlib,json,resource,sys
import index as b
import store

MAX=512*1024*1024
N=270000
assert MAX==b.MAX_ARCHIVE
item={
 'type':2, 'created_at':b.START, 'group':b.GROUP, 'quota':15,
 'upstream_request_id':'final-example',
 'other':json.dumps({'stream_status':{'status':'ok','response_status':'incomplete'},'admin_info':{
 'incomplete_reason':'content_filter','content_filter':True, 'usage_source':'estimated_input',
 'upstream_usage':{'input_tokens':None,'cached_tokens':0},'request_policy':[
 {'attempt':1,'upstream_http_status':429,'upstream_dispatched':'sent','upstream_request_id':'prior-example'},
 {'attempt':2,'upstream_http_status':200,'upstream_dispatched':'sent'}]}})}
start=b'{"id":'
suffix=b','+b.compact(item)[1:]+b'\n'
def gz(payload):return gzip.compress(payload,compresslevel=0,mtime=0)
line_size=1987
suffix=suffix[:-1]+b' '*(line_size-len(start)-10-len(suffix))+b'\n'
def gen():
    total=0
    for i in range(0,N,100):
        blk=gz(b''.join(start+str(2999999999-j).encode()+suffix for j in range(i,i+100)))
        total+=len(blk)
        yield blk
    r=b.compact(dict(success=True,data=dict(count=N)))
    pad=MAX-total-len(gz(r+b'\n'))
    for tries in range(4):
        last=gz(r+b' '*pad+b'\n')
        delta=MAX-total-len(last)
        if not delta:break
        pad+=delta
    assert total+len(last)==MAX
    yield last

class Streaming:
    def __init__(self):
        self.source=gen()
        self.buf=bytearray()
        self.headers=Message()
        self.status=200
        self.headers['Content-Type']='application/x-ndjson'
        self.headers['Content-Length']=str(MAX)
        self.headers['Content-Encoding']='gzip'
    def getheader(self,name,default=None):return self.headers.get(name,default)
    def __enter__(self):return self
    def __exit__(self,*args):pass
    def read(self,n):
        assert 1<=n<=262144
        while len(self.buf)<n:
            block=next(self.source,None)
            if not block:break
            self.buf.extend(block)
        data=bytes(self.buf[:n]);del self.buf[:n]
        return data

class Reply(BytesIO):
    def __init__(self,payload=b'',status=200):
        super().__init__(payload);self.status=status;self.length=len(payload)
    def getheader(self,*args):return str(self.length)

class FakeNetwork:
    marker=None
    archive=None
    peak_disk=0
    def __init__(self,*a,**kw):pass
    def request(self,method,path,body=None,headers=None):
        if path.startswith('/api/log/export?'):
            self.reply=Streaming()
        elif method=='PUT':
            if path.endswith('.ndjson.gz'):
                digest=hashlib.sha256()
                md5=hashlib.md5()
                n=0
                while buf:=body.read(128*1024):
                    digest.update(buf);md5.update(buf);n+=len(buf)
                assert n==MAX and headers['content-length']==str(n)
                assert headers['content-md5']==base64.b64encode(md5.digest()).decode('ascii')
                type(self).peak_disk=body.rest.tell()
                type(self).archive=digest.hexdigest()
            else:
                type(self).marker=body
            self.reply=Reply()
        elif path.endswith('.ndjson.gz'):
            self.reply=Streaming()
        elif path.endswith('.complete.json'):
            self.reply=Reply(self.marker) if self.marker else Reply(b'<Error><Code>NoSuchKey</Code></Error>',404)
        else:
            raise AssertionError()
    def getresponse(self):return self.reply
    def close(self):pass
def test():
    t0=time.monotonic()
    client=store.Store('offline','fake',dict(access_key_id='example',access_key_secret='fake',security_token='temporary'))
    with patch.object(b,'AWS',FakeNetwork),patch.object(store,'HTTPSConnection',FakeNetwork),patch.object(b,'token_from',return_value='offline'):
        a=b.backup_hour(client,b.START,t0+485)
        t1=time.monotonic()
        assert a['status']=='saved' and a['sha256']==FakeNetwork.archive and a['count']==N and a['bytes']==MAX
        assert FakeNetwork.peak_disk==MAX-b.MEMORY_PREFIX
        print('saved',a['count'],'bytes',a['bytes'],'disk',FakeNetwork.peak_disk,'s',round(t1-t0,3),flush=True)
        verified=b.backup_hour(client,b.START,t0+485,verify=True)
        t2=time.monotonic()
        assert verified['status']=='verified'
        print('verified', verified['count'],'s',round(t2-t1,3),'peak RSS MiB',round(resource.getrusage(resource.RUSAGE_SELF).ru_maxrss/(1048576 if sys.platform=='darwin' else 1024),1),flush=True)
    with closing(b.ArchiveBuffer(t0+485)) as buf:
        for chunk in gen():buf.write(chunk)
        try:buf.write(b'x')
        except b.BackupError:print('rejected',MAX+1,flush=True)
        else:raise AssertionError
test()
