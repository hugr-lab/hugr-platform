"""A Flight session leaves a draining node (spec 040): two real nodes, the real ADBC driver.

The front is told that a node drains by a file of labels, as the node's Lease tells it in a cluster; the node itself
by acl_drain(), on the operator's console the run holds open.
"""
import os
import subprocess
import sys
import time

import adbc_driver_flightsql.dbapi as dbapi
from adbc_driver_flightsql import DatabaseOptions

uri, token, work, mint = sys.argv[1:5]
asked = 0


def check(what, ok, seen=None):
    if not ok:
        print(f"FAIL: {what}: {seen!r}")
        sys.exit(1)
    print(f"ok - {what}")


def connect(token=token):
    conn = dbapi.connect(uri, db_kwargs={DatabaseOptions.AUTHORIZATION_HEADER.value: f"Bearer {token}",
                                         DatabaseOptions.WITH_COOKIE_MIDDLEWARE.value: "true"}, autocommit=True)
    return conn


def console(node, sql):
    """One answer of the node's operator."""
    global asked
    asked += 1
    out = f"{work}/asked{asked}"
    with open(f"{work}/{node}.in", "w") as f:
        f.write(f"COPY ({sql}) TO '{out}' (HEADER false);\n")
    return wait(lambda: open(out).read().strip() if os.path.exists(out) else None)


def wait(read):
    for _ in range(600):
        got = read()
        if got:
            return got
        time.sleep(0.05)
    return None


def sessions(node):
    return int(console(node, "SELECT json_array_length(acl_sessions())"))


def drain(*nodes):
    """These nodes drain, the others serve."""
    for node in ("node-1", "node-2"):
        console(node, f"SELECT {'acl_drain' if node in nodes else 'acl_resume'}()::VARCHAR")
    with open(f"{work}/drains.new", "w") as f:
        f.write(" ".join(nodes))
    os.rename(f"{work}/drains.new", f"{work}/drains")
    time.sleep(0.5)  # the front reads the file every 0.1 s


def one(conn, sql):
    """A statement on a cursor of its own: one that runs the same text again runs the statement it prepared before."""
    with conn.cursor() as cur:
        cur.execute(sql)
        row = cur.fetchone()  # none of a SET
        return row and row[0]


NODE = "SELECT v FROM t"
OTHER = {"node-1": "node-2", "node-2": "node-1"}

with connect() as conn:
    home = one(conn, NODE)
    one(conn, "SET TimeZone = 'Asia/Tokyo'")
    drain(home)
    got = one(conn, NODE)
    check("the next statement is answered by the other node", got == OTHER[home], got)
    zone = one(conn, "SELECT current_setting('TimeZone')")
    check("the session's setting went with it", zone == "Asia/Tokyo", zone)
    check("no session is left on the node it left", wait(lambda: sessions(home) == 0), sessions(home))
    check("the session is on the new one", sessions(OTHER[home]) == 1, sessions(OTHER[home]))
    drain(OTHER[home])
    check("and it goes back when that one drains", one(conn, NODE) == home)

for what, hold, release in (("a temporary table", "CREATE TEMP TABLE mine(i INTEGER)", "DROP TABLE mine"),
                            ("a transaction", "BEGIN", "COMMIT")):
    drain()
    with connect() as conn:
        home = one(conn, NODE)
        one(conn, hold)
        drain(home)
        check(f"{what} holds the session", [one(conn, NODE) for _ in range(3)] == [home] * 3)
        one(conn, release)
        check(f"without {what} it goes", one(conn, NODE) == OTHER[home])

drain()
until = int(time.time()) + 5
short = subprocess.run([mint, str(until)], check=True, capture_output=True, text=True).stdout.strip()
with connect(short) as conn:
    home = one(conn, NODE)
    time.sleep(max(0.0, until + 1 - time.time()))  # the token's own time: nothing else to wait for
    drain(home)
    check("a session whose token expired stays, and works", [one(conn, NODE) for _ in range(3)] == [home] * 3)

drain()
with connect() as conn, conn.cursor() as kept:
    home = one(conn, NODE)
    kept.execute(NODE)
    drain(home)
    check("an open prepared statement holds the session", one(conn, NODE) == home)
    kept.execute(NODE)
    check("and runs", kept.fetchone()[0] == home)
    kept.close()
    check("once it is closed the session goes", one(conn, NODE) == OTHER[home])

drain()
with connect() as conn, conn.cursor() as reading:
    home = one(conn, NODE)
    reading.execute("SELECT id FROM big")
    reader = reading.fetch_record_batch()
    n = reader.read_next_batch().num_rows
    drain(home)
    n += sum(b.num_rows for b in reader)
    check("a result being read is read to its end", n == 2000000, n)
drain()
