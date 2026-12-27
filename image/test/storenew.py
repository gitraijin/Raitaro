"""Installs apps of the store on a fresh node and uses each like somebody who just got it:
./test.sh store-new [APP...]. The packages come from store/ of this checkout, so a new one
needs no new image. Needs the internet."""
import base64, http.client, io, json, os, pathlib, re, ssl, subprocess, sys, tarfile, time, urllib.parse
from vm import VM, wait

IMAGE, only = sys.argv[1], sys.argv[2:]
STORE = pathlib.Path("/work/store")
began, passed, failed = time.time(), 0, []
vm = VM("storenew" + os.environ.get("PART", ""), IMAGE, ram=int(os.environ.get("RAM", 9216)))
app = lambda args, **k: vm.ssh(f"sudo raitaro app {args} 2>&1", timeout=1500, **k)
secret = lambda id: app(f"password {id}").split()[-1]
CTX = ssl._create_unverified_context()


def http_(port, path="/", body=None, headers=None, tls=False, form=False, method=None):
    """(status, headers, body) through a tunnel: the port as the home network sees it."""
    c = http.client.HTTPSConnection("127.0.0.1", port, timeout=40, context=CTX) if tls else http.client.HTTPConnection("127.0.0.1", port, timeout=40)
    h = dict(headers or {})
    if form: data = urllib.parse.urlencode(body); h["Content-Type"] = "application/x-www-form-urlencoded"
    elif body is not None: data = json.dumps(body); h["Content-Type"] = "application/json"
    else: data = None
    try:
        c.request(method or ("GET" if body is None else "POST"), path, data, h)
        r = c.getresponse()
        return r.status, dict(r.getheaders()), r.read(3_000_000).decode(errors="replace")
    except (OSError, http.client.HTTPException) as e:
        return 0, {}, str(e)
    finally:
        c.close()


def basic(user, password): return {"Authorization": "Basic " + base64.b64encode(f"{user}:{password}".encode()).decode()}


def need(what, ok, detail=""):
    if not ok: raise AssertionError(f"{what}: {str(detail)[:500]}")


# What each app has to do beyond showing its page. p is its password.
def artcraft(g, p):
    need("closed without the password", g("/")[0] == 401); need("open with it", g("/", headers=basic("artcraft", p))[0] == 200)
    need("the shared files", "projects" in vm.ssh("sudo docker exec raitaro-artcraft-desktop-1 ls /"))
    vm.ssh("sudo docker exec -u 1000 raitaro-artcraft-desktop-1 touch /projects/from-artcraft && sudo ls /data/files/from-artcraft")
    need("a desktop runs", wait("desktop", lambda: vm.ssh("sudo docker top raitaro-artcraft-desktop-1 | grep -cE 'openbox|labwc|Xvfb|selkies'", check=False) not in ("", "0"), 60) is not False)
def openclaw(g, p):
    need("the page, through the proxy with https", "<html" in g("/")[2].lower(), g("/"))
    ask = lambda token: g("/tools/invoke", {"tool": "nothing"}, {"Authorization": "Bearer " + token})
    wait("it has started", lambda: ask(p)[0] not in (0, 502, 503), 90)
    need("a wrong token is refused", ask("wrong")[0] == 401, ask("wrong"))
    need("the token opens it", ask(p)[0] in (200, 400, 404), ask(p))
    r = g("/", headers={"Connection": "Upgrade", "Upgrade": "websocket", "Sec-WebSocket-Version": "13", "Sec-WebSocket-Key": "dGhlIHNhbXBsZSBub25jZQ=="})
    need("websocket", r[0] == 101, r)
def transmission(g, p):
    need("closed without the password", g("/transmission/web/")[0] == 401)
    a = basic("admin", p); r = g("/transmission/rpc", {"method": "session-get"}, a); a["X-Transmission-Session-Id"] = r[1].get("X-Transmission-Session-Id", "")
    r = g("/transmission/rpc", {"method": "session-get"}, a); need("downloads go to the shared files", "/files/Downloads" in r[2], r)
def paperless(g, p):
    r = g("/api/token/", {"username": "admin", "password": p}); need("sign in", r[0] == 200, r)
    a = {"Authorization": "Token " + json.loads(r[2])["token"]}
    vm.ssh("echo 'Invoice number 4711 from the baker' | sudo tee /data/files/Scans/bill.txt >/dev/null; sudo chown 1000:1000 /data/files/Scans/bill.txt")
    wait("the scan is taken in and found", lambda: json.loads(g("/api/documents/?query=baker", headers=a)[2])["count"] == 1, 240)
def stirling_pdf(g, p): need("status", "UP" in g("/api/v1/info/status")[2], g("/api/v1/info/status"))
def audiobookshelf(g, p):
    r = g("/init", {"newRoot": {"username": "root", "password": "test1234"}}); need("first account", r[0] == 200, r)
    need("sign in", g("/login", {"username": "root", "password": "test1234"})[0] == 200)
def navidrome(g, p): r = g("/auth/createAdmin", {"username": "a", "password": "test1234"}); need("first account", r[0] == 200 and "token" in r[2], r)
def actual(g, p):
    r = g("/account/bootstrap", {"password": "test1234"}); need("password set", r[0] == 200 and "token" in r[2], r)
    need("isolated page", {k.lower(): v for k, v in g("/")[1].items()}.get("cross-origin-opener-policy") == "same-origin")
def searxng(g, p):
    r = g("/search?q=bitcoin&format=json"); need("finds something", r[0] == 200 and len(json.loads(r[2])["results"]) > 0, r[2][:300])
def n8n(g, p):
    wait("n8n", lambda: g("/rest/settings")[0] == 200, 120)
    r = g("/rest/owner/setup", {"email": "a@example.com", "firstName": "A", "lastName": "B", "password": "Store-test-1"}); need("first account", r[0] == 200, r)
def memos(g, p): need("healthy", g("/healthz")[0] == 200, g("/healthz"))
def karakeep(g, p):
    r = g("/api/health"); need("healthy", r[0] == 200, r)
    who = {"email": "a@example.com", "password": "Store-test-1"}
    r = g("/api/auth/sign-up/email", {"name": "A", **who}, {"Host": "node.tail1.ts.net:3005", "Origin": "https://node.tail1.ts.net:3005"}); need("first account, under any name of the node", r[0] == 200, r)
    r = g("/api/trpc/apiKeys.exchange", {"json": {"keyName": "t", **who}}); need("a key", r[0] == 200, r)
    a = {"Authorization": "Bearer " + json.loads(r[2])["result"]["data"]["json"]["key"]}
    r = g("/api/v1/bookmarks", {"type": "link", "url": "https://bitcoin.org/en/"}, a); need("takes a link", r[0] in (200, 201), r)
    id = json.loads(r[2])["id"]
    wait("the page is fetched", lambda: json.loads(g(f"/api/v1/bookmarks/{id}", headers=a)[2])["content"].get("title"), 90)
    wait("its picture is taken by the browser", lambda: any(x["assetType"] == "screenshot" for x in json.loads(g(f"/api/v1/bookmarks/{id}", headers=a)[2])["assets"]), 90)
    wait("the search finds it", lambda: json.loads(g("/api/v1/bookmarks/search?q=bitcoin", headers=a)[2])["bookmarks"], 60)
def mealie(g, p): r = g("/api/auth/token", {"username": "changeme@example.com", "password": "MyPassword"}, form=True); need("first sign in", r[0] == 200, r)
def syncthing(g, p):
    need("closed without the password", g("/rest/system/status")[0] == 403)
    sign = lambda q: g("/rest/noauth/auth/password", {"username": "admin", "password": q})[0]
    need("open with it", sign("wrong") == 403 and sign(p) in (200, 204), sign(p))
def it_tools(g, p): pass
def freshrss(g, p):
    r = g("/api/greader.php/accounts/ClientLogin", {"Email": "admin", "Passwd": p}, form=True); need("api sign in", r[0] == 200 and "Auth=" in r[2], r)
    a = {"Authorization": "GoogleLogin auth=" + r[2].split("Auth=")[1].split()[0]}
    r = g("/api/greader.php/reader/api/0/subscription/quickadd", {"quickadd": "https://bitcoinops.org/feed.xml"}, a, form=True); need("takes a feed", r[0] == 200 and '"numResults":1' in r[2].replace(" ", ""), r)
def changedetection(g, p): pass
def ntfy(g, p):
    need("closed without the password", g("/test", {"a": 1})[0] == 403); a = basic("admin", p)
    need("sends", g("/test", {"a": 1}, a)[0] == 200); need("receives", '"event":"message"' in g("/test/json?poll=1", headers=a)[2])
def romm(g, p): r = g("/api/heartbeat"); need("healthy", r[0] == 200, r)
def forgejo(g, p): r = g("/api/v1/version"); need("api", r[0] == 200, r); need("the page knows its address", "http://localhost:3000" not in g("/")[2])
def trilium(g, p): r = g("/api/health-check"); need("healthy", r[0] == 200, r)
def metube(g, p): need("version", g("/version")[0] == 200); vm.ssh("sudo docker exec raitaro-metube-web-1 sh -c 'touch /files/Videos/x || mkdir -p /files/Videos'")


NEW = ["artcraft", "openclaw", "transmission", "paperless", "stirling-pdf", "audiobookshelf", "navidrome", "actual", "searxng", "n8n", "memos",
       "karakeep", "mealie", "syncthing", "it-tools", "freshrss", "changedetection", "ntfy", "romm", "forgejo", "trilium", "metube"]


def try_app(id):
    global passed
    yml = (STORE / id / "app.yml").read_text()
    port, tls = int(re.search(r"\{ port: (\d+)", yml)[1]), "https: true" in yml
    buf = io.BytesIO()
    with tarfile.open(fileobj=buf, mode="w") as t: t.add(STORE / id, id)
    subprocess.run(["ssh", "-i", str(vm.key), "-p", str(vm.ssh_port), "-o", "StrictHostKeyChecking=no", "-o", "UserKnownHostsFile=/dev/null", "-o", "LogLevel=ERROR",
                    "raitaro@127.0.0.1", "sudo raitaro app add -"], input=buf.getvalue(), check=True, capture_output=True)
    start = time.time()
    app(f"install {id}")
    pulled = time.time() - start
    tunnel = subprocess.Popen(["ssh", "-N", "-i", str(vm.key), "-p", str(vm.ssh_port), "-o", "StrictHostKeyChecking=no", "-o", "UserKnownHostsFile=/dev/null", "-o", "LogLevel=ERROR",
                               "-L", f"{port}:127.0.0.1:{port}", "raitaro@127.0.0.1"])
    try:
        g = lambda path="/", body=None, headers=None, **k: http_(port, path, body, headers, tls=tls, **k)
        wait(f"{id} answers", lambda: g()[0] in (200, 301, 302, 303, 307, 308, 401, 403), 300)
        up = time.time() - start - pulled
        globals()[id.replace("-", "_")](g, secret(id) if "\nlogin:" in yml else "")
        count = lambda: vm.ssh(f"sudo docker ps -a --filter name=raitaro-{id}- --format '{{{{.Names}}}}' | xargs sudo docker inspect -f '{{{{.Name}}}} {{{{.RestartCount}}}} {{{{.State.Status}}}}'")
        before = count(); time.sleep(8)
        need("nothing starts again and again", before == count() and "exited" not in before and "restarting" not in before, before + " / " + count())
        mem = vm.ssh(f"sudo docker stats --no-stream --format '{{{{.Name}}}} {{{{.MemUsage}}}}' | grep raitaro-{id}- | awk '{{print $1\"=\"$2}}'").replace(f"raitaro-{id}-", "").split()
        app(f"restart {id}"); wait(f"{id} answers after a restart", lambda: g()[0] in (200, 301, 302, 303, 307, 308, 401, 403), 200)
        passed += 1
        print(f"ok   {time.time() - began:5.0f}s {id}: install {pulled:.0f}s, start {up:.0f}s, {' '.join(mem)}", flush=True)
    except Exception as e:
        failed.append(id)
        logs = vm.ssh(f"for c in $(sudo docker ps -aq --filter name=raitaro-{id}-); do sudo docker inspect -f '== {{{{.Name}}}} {{{{.State.Status}}}} {{{{.RestartCount}}}}' $c; sudo docker logs --tail 25 $c 2>&1 | cut -c1-260; done", check=False)
        print(f"FAIL {time.time() - began:5.0f}s {id}: {type(e).__name__} {e}\n{logs}\n", flush=True)
    finally:
        tunnel.kill()
        app(f"remove {id}", check=False)
        vm.ssh("sudo docker image prune -af >/dev/null 2>&1", check=False, timeout=200)


vm.start(); vm.wait_ssh()
vm.ssh("raitaro setup --chain prune --network regtest --name node")
wait("wallet", lambda: json.loads(vm.ssh("raitaro status --json", timeout=20))["lightning"]["state"] == "no-wallet", 180)
for id in only or NEW:
    try: try_app(id)
    except Exception as e: failed.append(id); print(f"FAIL {time.time() - began:5.0f}s {id}: {e}", flush=True)
vm.stop()
print(f"{passed} apps passed, failed: {failed or 'none'}")
sys.exit(1 if failed else 0)
