import concurrent.futures as cf
import json
import math
import os
from pathlib import Path
import signal
import socket
import sqlite3
import subprocess
import sys
import time
import urllib.error
import urllib.request

work, here, backend = map(Path, sys.argv[1:])
pilot = os.environ.get('FAZWAZ_AUDIT_PILOT') == '1'
print(os.uname(), 'logical_cpus', os.cpu_count(), flush=True)
ppm = work / 'photo.ppm'
ppm.write_bytes(b'P6\n320 180\n255\n' + b'\x99\x80\x42' * (320 * 180))
subprocess.run(['cwebp', '-quiet', str(ppm), '-o', str(work/'images/item.webp')], check=True)

def call(path, data=None):
    req = urllib.request.Request(url + path, None if data is None else json.dumps(data).encode(),
                                 {'Content-Type': 'application/json'})
    try:
        with urllib.request.urlopen(req, timeout=13) as r:
            return r.status, json.load(r)
    except urllib.error.HTTPError as e:
        return e.code, json.load(e)

def require(path, status, data=None):
    response = call(path, data)
    assert response[0] == status, (path, response)
    return response[1]

def counts():
    with sqlite3.connect(ana) as db:
        return dict(db.execute('SELECT event_type,count(*) FROM events WHERE client_id IN '
            '(SELECT id FROM clients WHERE telegram_user_id<2000000) GROUP BY event_type').fetchall() +
            [('requests', db.execute('SELECT count(*) FROM rental_requests').fetchone()[0])])

def quant(values):
    x = sorted(values)
    return [round(sum(x)/len(x), 2)] + [round(x[math.ceil(len(x)*p)-1], 2) for p in (.5,.95,.99)]

for size in ((120,) if pilot else (120, 20000)):
    cat, ana = [work / f'{name}-{size}.sqlite' for name in ('catalog','analytics')]
    with sqlite3.connect(cat) as db:
        db.executescript((here/'fixture.sql').read_text())
        for i in range(1, size+1):
            district = 1 + (i//2)%2
            db.execute('INSERT INTO listings VALUES(?,?,?,?,?,?,?,?,?,1,40,NULL,NULL,NULL,NULL,NULL,NULL,3,'
                       "'not_allowed','from_date','2035-01-02',10000,'RUB','Phuket',8,98,?)",
                       (i,f'Объект {i}','Тестовое описание','villa' if i%2 else 'condo',40000+i%1000,
                        'RUB',district,2*(district-1)+1+(i//4)%2,1+(i//8)%2,2*i-1))
            db.executemany('INSERT INTO photos VALUES(?,?,?,?)', [(2*i-1,i,1,'item.webp'),(2*i,i,2,'item.webp')])
        db.execute('ANALYZE')
        print('PLANS', size, [db.execute('EXPLAIN QUERY PLAN '+q).fetchall() for q in (
            'SELECT count(*) FROM listings WHERE district_id=1 AND monthly_price>=40000',
            'SELECT unit_id FROM listings ORDER BY monthly_price, unit_id LIMIT 5 OFFSET 50',
            'SELECT unit_id, count(*) FROM photos WHERE unit_id IN (1,2,3,4,5) GROUP BY unit_id')], flush=True)
    with sqlite3.connect(ana) as db:
        db.executescript((backend/'migrations/0001_analytics.sql').read_text())
        db.executescript("CREATE TABLE schema_migrations(version INTEGER PRIMARY KEY, applied_at_ns INTEGER NOT NULL);"
                         "INSERT INTO schema_migrations VALUES(1,1); INSERT INTO clients VALUES(1,9999999,'legacy',NULL,NULL,1,1);"
                         "INSERT INTO events VALUES(1,1,'start',NULL,1234);")
        if size > 120:
            db.execute("WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i+1 FROM n WHERE i<100000) "
                       "INSERT INTO events(client_id,event_type,occurred_at_ns) SELECT 1,'start',i FROM n")
    with socket.socket() as sock:
        sock.bind(('127.0.0.1',0))
        port = sock.getsockname()[1]
    url = f'http://127.0.0.1:{port}'
    log = (work/f'backend-{size}.log').open('w')
    proc = subprocess.Popen([work/'backend'], stdout=log, stderr=log, env=dict(os.environ,
        FAZWAZ_ADDR=f'127.0.0.1:{port}', FAZWAZ_DB=str(cat), FAZWAZ_ANALYTICS_DB=str(ana), FAZWAZ_IMAGES_ROOT=str(work/'images')))
    try:
        for _ in range(100):
            try:
                require('/health',200)
                break
            except OSError:
                time.sleep(.03)
        else:
            raise RuntimeError('backend startup failed')
        with sqlite3.connect(ana) as db:
            assert db.execute('SELECT * FROM events WHERE id=1').fetchone() == (1,1,'start',None,1234,None,None,None,None)
            assert db.execute('PRAGMA integrity_check').fetchone() == ('ok',)
            assert db.execute('PRAGMA foreign_key_check').fetchall() == []
            assert db.execute('SELECT version FROM schema_migrations ORDER BY version').fetchall() == [(1,),(2,),(3,)]
            print('MIGRATION', size, db.execute('SELECT count(*) FROM events').fetchone()[0], flush=True)
        for n in ((5,10) if pilot else (1,5,10,25,50,100)):
            before = counts()
            result = subprocess.run([work/'bot.test','-test.run','^TestAuditLoad$','-test.v'], text=True,
                   capture_output=True, timeout=180, env=dict(os.environ,AUDIT_N=str(n),AUDIT_URL=url,
                   AUDIT_IMAGES=str(work/'images'),AUDIT_BASE=str(n*10000),AUDIT_MODE='pilot' if pilot else 'normal'))
            (work/f'bot-{size}-{n}.log').write_text(result.stdout+result.stderr)
            after = counts()
            delta = {k:v-before.get(k,0) for k,v in after.items()}
            print('FLOW',size,n,result.returncode,
                  [line for line in result.stdout.splitlines() if line.startswith('AUDIT ')],delta,flush=True)
            if result.returncode or any(delta.get(k,0)!=n for k in ('start','search','listing_open','contact_manager','requests')):
                if pilot:
                    raise RuntimeError(f'incomplete pilot flow for {n} users')
                break
            if pilot:
                with sqlite3.connect(ana) as db:
                    rows = db.execute("""
                        SELECT count(*) FROM request_notifications n
                        JOIN rental_requests r ON r.id = n.request_id
                        JOIN clients c ON c.id = r.client_id
                        WHERE c.telegram_user_id > ? AND c.telegram_user_id <= ? AND n.status = 'delivered'
                    """, (n * 10000, n * 10000 + n)).fetchone()[0]
                    assert rows == n, (n, rows)
                    assert db.execute("""
                        SELECT count(*) FROM events e JOIN clients c ON c.id = e.client_id
                        WHERE c.telegram_user_id > ? AND c.telegram_user_id <= ? AND e.event_type='search'
                        AND e.result_count > 0
                    """, (n * 10000, n * 10000 + n)).fetchone()[0] == n
        if pilot:
            continue
        if size == 120:
            for mode in ('empty','lost','429','queue'):
                n = 1 if mode != 'queue' else 2
                result = subprocess.run([work/'bot.test','-test.run','^TestAuditLoad$','-test.v'], text=True,
                       capture_output=True,timeout=45,env=dict(os.environ,AUDIT_N=str(n),AUDIT_URL=url,
                       AUDIT_IMAGES=str(work/'images'),AUDIT_BASE=str(700000+1000*('empty','lost','429','queue').index(mode)),AUDIT_MODE=mode))
                (work/f'fault-{mode}.log').write_text(result.stdout+result.stderr)
                print('FAULT',mode,result.returncode,[line for line in result.stdout.splitlines() if line.startswith('AUDIT ')],counts(),flush=True)
            uid=900000
            p='/api/v1/'
            s={'telegram_user_id':uid,'source':'repeat_campaign'}
            require(p+'clients/start',200,s)
            require(p+'clients/start',200,{'telegram_user_id':uid})
            dates={'telegram_user_id':uid,'submission_key':'1'*32,'filters':{},
                   'unit_id':1,'manager_ids':[42],'check_in':'2032-02-29','check_out':'2032-03-01'}
            first=require(p+'requests',200,dates)
            assert first == require(p+'requests',200,dates)
            require(p+'requests',409,dict(dates,check_out='2032-03-02'))
            for j,pair in enumerate([('31.02.2032','2032-03-01'),('2031-02-29','2031-03-01'),
                    ('2032-02-29','2032-02-29'),('2032-02-29','2032-02-28')],2):
                require(p+'requests',400,dict(dates,submission_key=f'{j:032x}',check_in=pair[0],check_out=pair[1]))
            require(p+'requests',200,dict(dates,submission_key='8'*32, check_in='9999-12-30',check_out='9999-12-31'))
            require(p+'events',404,{'telegram_user_id':uid+1,'event_type':'listing_open','unit_id':1})
            print('DATES/IDEMPOTENCY',first,flush=True)
            with sqlite3.connect(ana) as lock:
                lock.execute('BEGIN IMMEDIATE')
                ts=time.monotonic()
                require(p+'events',503,{'telegram_user_id':uid,'event_type':'search','filters':{}})
                print('LOCK 503 elapsed',round(time.monotonic()-ts,2),flush=True)
                lock.rollback()
            require(p+'events',201,{'telegram_user_id':uid,'event_type':'search','filters':{}})
            with sqlite3.connect(ana) as db:
                print('ANALYTICS SAMPLE',db.execute('SELECT c.telegram_user_id,e.event_type,e.unit_id,e.source,e.filters,e.occurred_at_ns FROM events e JOIN clients c ON c.id=e.client_id WHERE c.telegram_user_id IN(10001,701001,900000) ORDER BY e.id').fetchall(),flush=True)
                print('REQUEST SAMPLE',db.execute('SELECT c.telegram_user_id,r.submission_key,r.unit_id,r.filters,r.check_in,r.check_out FROM rental_requests r JOIN clients c ON c.id=r.client_id WHERE c.telegram_user_id IN(10001,701001,900000)').fetchall(),flush=True)
        for n in (1,5,10,25,50,100):
            def burst(i):
                ts=time.perf_counter()
                uid=3000000+i
                p='/api/v1/'
                responses = [call('/health')[0], call(p+'filters?price_min=40000')[0],
                    call(p+'listings?page=11&page_size=5')[0], call(p+'listings/1')[0],
                    call(p+'clients/start',{'telegram_user_id':uid})[0],
                    call(p+'events',{'telegram_user_id':uid,'event_type':'search','filters':{}})[0]]
                req={'telegram_user_id':uid,'submission_key':f'{n*1000+i:032x}','filters':{},'unit_id':1,'manager_ids':[42],'rental_term':'3 месяца'}
                responses.extend(call(p+'requests',req)[0] for _ in range(2))
                return (time.perf_counter()-ts)*1000,responses
            ts=time.perf_counter()
            with cf.ThreadPoolExecutor(n) as pool:
                samples=list(pool.map(burst,range(n)))
            wall=time.perf_counter()-ts
            statuses=[code for _,status in samples for code in status]
            print('BURST',size,n,'wall',round(wall,3),'rps',round(len(statuses)/wall,1),'ms',quant([ms for ms,_ in samples]),'status',{k: statuses.count(k) for k in set(statuses)},flush=True)
            require('/health',200)
            if any(s not in (200,201) for s in statuses):
                break
        with sqlite3.connect(ana) as db:
            print('FINAL',size,db.execute('SELECT event_type,count(*) FROM events GROUP BY event_type').fetchall(),
                  db.execute('SELECT count(*) FROM rental_requests').fetchone(),ana.stat().st_size,flush=True)
    finally:
        proc.send_signal(signal.SIGTERM)
        pid,status,usage=os.wait4(proc.pid,0)
        proc.returncode=os.waitstatus_to_exitcode(status)
        print('BACKEND RESOURCES',size,'cpu sec',round(usage.ru_utime+usage.ru_stime,2),'max rss bytes',usage.ru_maxrss,
              'exit',proc.returncode,flush=True)
        log.close()
