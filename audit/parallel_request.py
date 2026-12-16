"""Test one submission against a disposable snapshot made by run.sh."""
import concurrent.futures
import json
import os
from pathlib import Path
import shutil
import socket
import sqlite3
import subprocess
import sys
import tempfile
import threading
import time
import urllib.request

source = Path(sys.argv[1]).resolve()
with tempfile.TemporaryDirectory(prefix='fazwaz-retry-') as scratch:
    root = Path(scratch)
    analytics = root / 'analytics.sqlite'
    with sqlite3.connect(source/'analytics-120.sqlite') as old, sqlite3.connect(analytics) as new:
        old.backup(new)
        assert new.execute('PRAGMA integrity_check').fetchone() == ('ok',)
    shutil.copyfile(source/'catalog-120.sqlite',root/'catalog.sqlite')
    with socket.socket() as listener:
        listener.bind(('127.0.0.1',0))
        port = listener.getsockname()[1]
    proc = subprocess.Popen([source/'backend'], env={**os.environ,
        'FAZWAZ_ADDR':f'127.0.0.1:{port}', 'FAZWAZ_DB':str(root/'catalog.sqlite'),
        'FAZWAZ_IMAGES_ROOT':str(source/'images'), 'FAZWAZ_ANALYTICS_DB':str(analytics)})
    def call(path, payload=None):
        url=f'http://127.0.0.1:{port}{path}'
        request=urllib.request.Request(url,None if payload is None else json.dumps(payload).encode(),
                                      {'Content-Type':'application/json'})
        with urllib.request.urlopen(request,timeout=12) as response:
            return json.load(response)
    try:
        for _ in range(100):
            try:
                call('/health')
            except OSError:
                time.sleep(.03)
            else:
                break
        uid=87654321
        call('/api/v1/clients/start',{'telegram_user_id':uid})
        key='9'*32
        payload={'telegram_user_id':uid,'submission_key':key,'filters':{},'unit_id':1,'manager_ids':[42],'rental_term':'Test'}
        start=threading.Event()
        def create(_):
            assert start.wait(12)
            return call('/api/v1/requests',payload)
        with concurrent.futures.ThreadPoolExecutor(16) as pool:
            pending=[pool.submit(create,i) for i in range(16)]
            start.set()
            receipts=[f.result() for f in pending]
        assert all(r==receipts[0] for r in receipts)
        with sqlite3.connect(analytics) as db:
            count=db.execute('SELECT count(*) FROM rental_requests WHERE submission_key=?',(key,)).fetchone()[0]
        assert count==1
        print(f'16 simultaneous HTTP calls, 16 identical receipts, {count} persisted row, backup integrity OK')
    finally:
        proc.terminate()
        assert proc.wait(timeout=12)==0
