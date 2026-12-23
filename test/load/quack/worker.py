"""Spec 020's quack clients: LOAD_USERS virtual users of one principal, each a duckdb of its own that attaches a node's
quack door (ATTACH 'quack:<door>' ... (TYPE quack, TOKEN ...)) - a seat on that node - and runs the classes of
LOAD_CLASSES (lines name|weight|rows_min|rows_max|sql, -1 for no bound; {rand:a:b} an integer in [a, b]; the attached
catalog is `remote`) for LOAD_SECONDS, attaching again with a fresh token every few minutes. It prints a table per
class and exits 1 when a statement answered wrong or failed. LOAD_PROBE=1 prints what `remote` holds and exits."""
import json, os, random, re, ssl, statistics, sys, threading, time, urllib.parse, urllib.request

import duckdb

DOOR, CA, TOKEN_URL, CLIENT = (os.environ[k] for k in ("LOAD_DOOR", "LOAD_CA", "LOAD_TOKEN_URL", "LOAD_CLIENT"))
SECRET = open(os.environ["LOAD_SECRET_FILE"]).read().strip()
RAND = re.compile(r"\{rand:(-?\d+):(-?\d+)\}")
JWT = re.compile(r"eyJ[A-Za-z0-9._-]*")


def trust():
    """the run's CA (the platform, a Keycloak of the run) beside the system's (Entra)"""
    ctx = ssl.create_default_context()
    ctx.load_verify_locations(cafile=CA)
    return ctx


def token():
    form = {"grant_type": "client_credentials", "client_id": CLIENT, "client_secret": SECRET}
    if os.environ.get("LOAD_TOKEN_SCOPE"):
        form["scope"] = os.environ["LOAD_TOKEN_SCOPE"]
    body = urllib.parse.urlencode(form).encode()
    with urllib.request.urlopen(urllib.request.Request(TOKEN_URL, data=body), context=trust(), timeout=30) as answer:
        return json.load(answer)["access_token"]


def attach():
    """a duckdb of its own, the door attached as remote with a fresh token"""
    con = duckdb.connect()
    con.execute("LOAD httpfs; LOAD quack")
    con.execute(f"SET GLOBAL ca_cert_file = '{CA}'")  # a COPY's own threads read it too
    con.execute(f"ATTACH 'quack:{DOOR}' AS remote (TYPE quack, TOKEN '{token()}')")
    return con


def main():
    if os.environ.get("LOAD_PROBE") == "1":
        # a probe: each class's SQL once, in order, its answer or its error
        con = attach()
        for line in open(os.environ["LOAD_CLASSES"]):
            if line.strip():
                sql = line.rstrip("\n").split("|", 4)[4]
                started = time.monotonic()
                try:
                    rows = con.execute(sql).fetchall()
                    print(f"ok   {(time.monotonic() - started) * 1000:8.1f} ms  {sql[:110]}  -> {str(rows[:3])[:120]}")
                except Exception as e:  # noqa: BLE001
                    print(f"fail {(time.monotonic() - started) * 1000:8.1f} ms  {sql[:110]}  -> "
                          + JWT.sub("<token>", str(e)).splitlines()[0][:200])
        return
    classes = []
    for line in open(os.environ["LOAD_CLASSES"]):
        if line.strip():
            name, weight, lo, hi, sql = line.rstrip("\n").split("|", 4)
            classes.append((name, int(weight), int(lo), int(hi), sql))
    deadline = time.monotonic() + int(os.environ["LOAD_SECONDS"])
    samples, lock, reattached = [], threading.Lock(), [0]

    def user(seed):
        r = random.Random(seed)
        con, opened = None, 0.0
        while time.monotonic() < deadline:
            name, _, lo, hi, sql = r.choices(classes, weights=[c[1] for c in classes])[0]
            sql = RAND.sub(lambda m: str(r.randint(int(m.group(1)), int(m.group(2)))), sql)
            started = time.monotonic()
            try:
                # the door checks the token at ATTACH: attach again before the IdP's token (5 minutes) runs out
                if con is None or time.monotonic() - opened > 240:
                    if con is not None:
                        con.close()
                        reattached[0] += 1
                    con, opened = attach(), time.monotonic()
                    started = time.monotonic()
                rows = len(con.execute(sql).fetchall())
                ok = (lo < 0 or rows >= lo) and (hi < 0 or rows <= hi)
                detail = "" if ok else f"{rows} rows, outside [{lo}, {hi}]"
            except Exception as e:  # noqa: BLE001 - every failure is the statement's outcome
                ok, detail = False, JWT.sub("<token>", str(e))[:200]
                if con is not None:
                    con.close()
                con = None
            with lock:
                samples.append((name, ok, (time.monotonic() - started) * 1000, detail))
            time.sleep(0.2)
        if con is not None:
            con.close()  # its seat and session go with it

    threads = [threading.Thread(target=user, args=(i,)) for i in range(int(os.environ["LOAD_USERS"]))]
    for t in threads:
        t.start()
    for t in threads:
        t.join()
    failures = 0
    print(f"{'quack class':22} {'count':>7} {'ok':>5} {'fail':>5} {'p50 ms':>9} {'p95 ms':>9} {'p99 ms':>9}")
    for name in sorted({s[0] for s in samples}):
        mine = [s for s in samples if s[0] == name]
        oks = sorted(s[2] for s in mine if s[1])
        bad = [s[3] for s in mine if not s[1]]
        failures += len(bad)
        q = (lambda p: oks[min(max(round(p / 100 * len(oks)) - 1, 0), len(oks) - 1)] if oks else 0.0)
        print(f"{name:22} {len(mine):7d} {len(oks):5d} {len(bad):5d} {q(50):9.1f} {q(95):9.1f} {q(99):9.1f}")
        for d in bad[:5]:
            print("    " + d)
    print(f"quack users {len(threads)}, attached again {reattached[0]}")
    if failures:
        print(f"{failures} quack statements answered wrong or failed")
        sys.exit(1)


main()
