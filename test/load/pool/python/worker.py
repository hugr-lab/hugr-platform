"""Spec 034's Python pool client: one hugr_acl.Pool whose threads act for the users of LOAD_POOL_USERS in turn. Each
answer says whom it was for (the subject the node saw, a reader's area) and is compared with the token that was sent.
The files are the Go client's (test/load/pool/go): users name|group|area|client id or @token file; classes
name|weight|group|check|sql. Exit 1 when a statement failed or was answered for somebody else."""
import base64, collections, json, os, random, re, ssl, sys, threading, time, urllib.parse, urllib.request

JWT = re.compile(r"eyJ[A-Za-z0-9._-]*")
RAND = re.compile(r"\{rand:(\d+):(\d+)\}")


def subject(token):
    try:
        body = token.split(".")[1]
        return json.loads(base64.urlsafe_b64decode(body + "=" * (-len(body) % 4))).get("sub", "")
    except (IndexError, ValueError):
        return ""


def judge(check, sub, area, rows, error):
    """(ok, answered for somebody else, detail)"""
    if check.startswith("!"):
        if error is None:
            return False, True, "answered, a refusal expected"
        return (True, False, "") if check[1:] in str(error) else (False, False, str(error))
    if error is not None:
        return False, False, str(error)
    if not sub or not rows:
        return False, False, "no answer to compare"
    for row in rows:
        if row[0] != sub:
            return False, True, "answered for another subject"
        if check == "area" and (len(row) < 2 or row[1] != area):
            return False, True, "a row of another area"
    return True, False, ""


class ClientToken:
    """an application's token, renewed a minute before its end"""

    def __init__(self, client, secret_file):
        self.client, self.secret_file, self.lock, self.token, self.until = client, secret_file, threading.Lock(), "", 0

    def __call__(self):
        with self.lock:
            if time.time() < self.until:
                return self.token
            form = {"grant_type": "client_credentials", "client_id": self.client,
                    "client_secret": open(self.secret_file).read().strip()}
            if os.environ.get("LOAD_TOKEN_SCOPE"):
                form["scope"] = os.environ["LOAD_TOKEN_SCOPE"]
            trust = ssl.create_default_context()
            trust.load_verify_locations(cafile=os.environ["LOAD_CA"])
            ask = urllib.request.Request(os.environ["LOAD_TOKEN_URL"], data=urllib.parse.urlencode(form).encode())
            with urllib.request.urlopen(ask, context=trust, timeout=30) as answer:
                got = json.load(answer)
            self.token, self.until = got["access_token"], time.time() + got["expires_in"] - 60
            return self.token


def lines(path, n):
    rows = [line.rstrip("\n").split("|", n - 1) for line in open(path) if line.strip()]
    assert all(len(row) == n for row in rows), path
    return rows


def report(tallies, times, details, out=sys.stdout):
    """the table; False when a statement failed, or none ran"""
    print(f"{'pool class':22} {'ok':>7} {'fail':>5} {'WRONG':>5} {'lost':>5} {'p50 ms':>9} {'p95 ms':>9} {'p99 ms':>9}", file=out)
    for name in sorted(tallies):
        t, s = tallies[name], sorted(times[name])
        at = lambda p: s[min(int(p * len(s)), len(s) - 1)] * 1000 if s else 0
        print(f"{name:22} {t['ok']:7} {t['fail']:5} {t['wrong']:5} {t['lost']:5} {at(.5):9.1f} {at(.95):9.1f} {at(.99):9.1f}",
              file=out)
        for detail, n in details[name].items():
            print(f"    {n} x {detail}", file=out)
    return bool(tallies) and not any(t["fail"] for t in tallies.values())


def main():
    import hugr_acl
    env = os.environ
    users = [("the pool", "pool", "", None)]
    for name, group, area, who in lines(env["LOAD_POOL_USERS"], 4):
        token = (lambda path=who[1:]: open(path).read().strip()) if who.startswith("@") else ClientToken(
            who, f"{env['LOAD_SECRETS']}/principal-{name}")
        users.append((name, group, area, token))
    classes = [(n, int(w), g, check, sql) for n, w, g, check, sql in lines(env["LOAD_CLASSES"], 5)]
    own = ClientToken(env["LOAD_CLIENT"], env["LOAD_SECRET_FILE"])  # only to know the pool's own subject
    options = {"acl.scope": env["LOAD_TOKEN_SCOPE"]} if env.get("LOAD_TOKEN_SCOPE") else None
    pool = hugr_acl.Pool("grpc+tls://" + env["LOAD_DOOR"], ca_file=env["LOAD_CA"], max_size=int(env["LOAD_POOL_SIZE"]),
                         timeout=180, affinity=env.get("LOAD_AFFINITY") != "0", options=options,
                         principal=hugr_acl.client_credentials(env["LOAD_CLIENT"], hugr_acl.secret_file(env["LOAD_SECRET_FILE"])))
    tallies, times = collections.defaultdict(collections.Counter), collections.defaultdict(list)
    details, lock = collections.defaultdict(collections.Counter), threading.Lock()
    deadline = time.monotonic() + int(env["LOAD_SECONDS"])

    def work():
        while time.monotonic() < deadline:
            name, group, area, source = random.choice(users)
            mine = [c for c in classes if c[2] in (group, "*")]
            if not mine:
                continue
            cls, _, _, check, sql = random.choices(mine, [c[1] for c in mine])[0]
            sql = RAND.sub(lambda m: str(random.randint(int(m[1]), int(m[2]))), sql).replace("{user}", name).replace(
                "{other}", random.choice([u[0] for u in users if u[1] == group and u[0] != name] or ["nobody"]))
            began, rows, error, lost, sent = time.monotonic(), [], None, False, ""
            try:
                sent = (source or own)()
                with pool.connection(act_as=sent if source else None) as con:
                    rows = con.execute(sql).fetchall()
            except hugr_acl.SessionLost as e:
                lost, error = True, e
            except Exception as e:  # noqa: BLE001 - every error is judged
                error = e
            took = time.monotonic() - began
            ok, wrong, detail = (False, False, str(error)) if lost else judge(check, subject(sent), area, rows, error)
            with lock:
                tallies[cls]["ok" if ok else "lost" if lost else "fail"] += 1
                tallies[cls]["wrong"] += wrong
                if ok:
                    times[cls].append(took)
                if detail and len(details[cls]) < 8:
                    details[cls][name + ": " + JWT.sub("<token>", detail).replace("\n", " ")[:240]] += 1
            time.sleep(0.1)

    threads = [threading.Thread(target=work) for _ in range(int(env["LOAD_USERS"]))]
    for t in threads:
        t.start()
    for t in threads:
        t.join()
    good = report(tallies, times, details)
    print(pool.stat())
    pool.close()
    sys.exit(0 if good else 1)


if __name__ == "__main__":
    main()
