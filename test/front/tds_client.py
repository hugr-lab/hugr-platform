"""SQL Server's clients at the front (spec 037): tds_client.py <the front's port> <node-1's own port>
<a folder with cert.pem and a token per role>. A platform's node keeps its native users in tresor, which is not
here: a login and a password are the demo's to check."""

import struct
import sys
import time

import mssql_python
import pymssql

FRONT, NODE, FOLDER = int(sys.argv[1]), int(sys.argv[2]), sys.argv[3]
ACCESS_TOKEN = 1256  # SQL_COPT_SS_ACCESS_TOKEN
failures = []


def check(name, got, want):
    held = got == want
    print(f"{'ok  ' if held else 'FAIL'} {name}: {got!r}")
    if not held:
        failures.append(name)


def odbc(user, port=FRONT, extra=""):
    with open(f"{FOLDER}/{user}", encoding="ascii") as file:
        token = file.read().strip().encode("utf-16-le")
    return mssql_python.connect(f"SERVER=127.0.0.1,{port};TrustServerCertificate=yes;{extra}", autocommit=True,
                                attrs_before={ACCESS_TOKEN: struct.pack("<I", len(token)) + token})


def ask(connection, query):
    cursor = connection.cursor()
    cursor.execute(query)
    return [tuple(row) for row in cursor.fetchall()]


def refusal(connect):
    try:
        connect().close()
        return "signed in"
    except (mssql_python.Error, pymssql.Error) as ex:
        return "Login failed for user" if "Login failed for user" in str(ex) else str(ex)


for user, node in (("near", "node-1"), ("far", "node-2")):
    for _ in range(3):
        with odbc(user) as connection:
            check(f"ODBC: {user} is served by", ask(connection, "SELECT v FROM t"), [(node,)])
    with odbc(user, extra=f"Encrypt=strict;ServerCertificate={FOLDER}/cert.pem;") as connection:
        check(f"ODBC over TDS 8: {user} is served by", ask(connection, "SELECT v FROM t"), [(node,)])
check("a node alone refuses another group's", refusal(lambda: odbc("far", port=NODE)), "Login failed for user")
check("ODBC: a login nobody has", refusal(lambda: mssql_python.connect(
    f"SERVER=127.0.0.1,{FRONT};UID=no-such-user;PWD=x;TrustServerCertificate=yes")), "Login failed for user")
check("FreeTDS: a login nobody has", refusal(lambda: pymssql.connect("127.0.0.1", "no-such-user", "x", port=str(FRONT))),
      "Login failed for user")


def seconds(port):
    with odbc("near", port=port, extra="PacketSize=16383;") as connection:
        cursor = connection.cursor()
        started = time.monotonic()
        cursor.execute("SELECT id, words FROM big")
        rows = 0
        while piece := cursor.fetchmany(50000):
            rows += len(piece)
        took = time.monotonic() - started
    check("rows read", rows, 3000000)
    return took


times = {port: min(seconds(port) for _ in range(2)) for port in (NODE, FRONT)}
print(f"3 million rows: {times[NODE]:.2f} s at the node, {times[FRONT]:.2f} s through the front")
sys.exit(1 if failures else 0)
