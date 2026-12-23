"""Spec 020's ETL runners: LOAD_USERS runners of the ETL principal, each running `dbt run` again and again for
LOAD_SECONDS on a local duckdb of its own (a random day each time), the platform attached through quack with a fresh
token per run. It prints a table of the runs and exits 1 when a run failed."""
import json, os, random, re, ssl, subprocess, sys, threading, time, urllib.parse, urllib.request

CA, TOKEN_URL, CLIENT = (os.environ[k] for k in ("LOAD_CA", "LOAD_TOKEN_URL", "LOAD_CLIENT"))
SECRET = open(os.environ["LOAD_SECRET_FILE"]).read().strip()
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
    with urllib.request.urlopen(urllib.request.Request(TOKEN_URL, data=body),
                                context=trust(), timeout=30) as answer:
        return json.load(answer)["access_token"]


def main():
    deadline = time.monotonic() + int(os.environ["LOAD_SECONDS"])
    runs, lock = [], threading.Lock()

    def runner(i):
        r = random.Random(i)
        while time.monotonic() < deadline:
            started = time.monotonic()
            env = dict(os.environ, LOAD_DB=f"/tmp/etl-{i}.duckdb", DBT_TARGET_PATH=f"/tmp/target-{i}",
                       DBT_LOG_PATH=f"/tmp/logs-{i}")
            try:
                env["ACL_TOKEN"] = token()
                # two layouts side by side: even runners keep their intermediate table in PostgreSQL, odd ones in
                # the DuckLake
                done = subprocess.run(["dbt", "run", *os.environ.get("LOAD_DBT_ARGS", "").split(), "--profiles-dir", ".",
                                       "--vars",
                                       json.dumps({"day_offset": r.randint(0, 58), "runner": i,
                                                   "stage": "staging" if i % 2 == 0 else "marts"})],
                                      env=env, capture_output=True, text=True, timeout=600)
                ok = done.returncode == 0
                detail = "" if ok else JWT.sub("<token>", (done.stdout + done.stderr)[-600:])
            except Exception as e:  # noqa: BLE001 - every failure is the run's outcome
                ok, detail = False, JWT.sub("<token>", str(e))[:300]
            with lock:
                runs.append((ok, (time.monotonic() - started) * 1000, detail))

    threads = [threading.Thread(target=runner, args=(i,)) for i in range(int(os.environ["LOAD_USERS"]))]
    for t in threads:
        t.start()
    for t in threads:
        t.join()
    oks = sorted(ms for ok, ms, _ in runs if ok)
    bad = [d for ok, _, d in runs if not ok]
    q = (lambda p: oks[min(max(round(p / 100 * len(oks)) - 1, 0), len(oks) - 1)] if oks else 0.0)
    print(f"{'dbt':22} {'runs':>7} {'ok':>5} {'fail':>5} {'p50 ms':>9} {'p95 ms':>9} {'max ms':>9}")
    print(f"{'dbt run (4 models)':22} {len(runs):7d} {len(oks):5d} {len(bad):5d} {q(50):9.1f} {q(95):9.1f} {q(100):9.1f}")
    for d in bad[:3]:
        print("    " + d.replace("\n", "\n    "))
    print(f"dbt runners {len(threads)}")
    if bad:
        print(f"{len(bad)} dbt runs failed")
        sys.exit(1)


if __name__ == "__main__":
    main()
