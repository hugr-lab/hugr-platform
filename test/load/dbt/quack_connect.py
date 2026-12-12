"""A dbt-duckdb plugin that puts dbt on the platform's node.

configure_connection: the platform attached as `remote` through quack (the front's quack door, LOAD_DOOR), its TLS
trusted by the run's CA (LOAD_CA) - set here, before the ATTACH: the profile's own settings reach only the cursors.
configure_cursor: every cursor dbt opens runs in a CONNECT block - its statements go whole to the server, where acl
reads them as the principal's (the models' SQL, dbt's DDL - duckdb-acl spec 113 - and its introspection), so the reads
and writes stay on the node and never pass through the client."""
import os

from dbt.adapters.duckdb.plugins import BasePlugin


class Plugin(BasePlugin):
    def configure_connection(self, conn):
        conn.execute("LOAD httpfs")
        conn.execute("LOAD quack")
        conn.execute(f"SET GLOBAL ca_cert_file = '{os.environ['LOAD_CA']}'")
        conn.execute(f"ATTACH 'quack:{os.environ['LOAD_DOOR']}' AS remote "
                     f"(TYPE quack, TOKEN '{os.environ['ACL_TOKEN']}')")

    def configure_cursor(self, cursor):
        cursor.execute("CONNECT remote")
