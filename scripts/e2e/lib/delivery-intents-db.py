#!/usr/bin/env python3

import ctypes
import importlib.util
import json
import os
from pathlib import Path
import sys

sys.dont_write_bytecode = True
spec = importlib.util.spec_from_file_location("loopback_dsn", Path(__file__).with_name("loopback-dsn.py"))
loopback = importlib.util.module_from_spec(spec)
spec.loader.exec_module(loopback)

CONNECTION_OK = 0
PGRES_COMMAND_OK = 1
PGRES_TUPLES_OK = 2


def database_library():
    library = loopback.libpq()
    library.PQconnectdb.restype = ctypes.c_void_p
    library.PQconnectdb.argtypes = [ctypes.c_char_p]
    library.PQstatus.restype = ctypes.c_int
    library.PQstatus.argtypes = [ctypes.c_void_p]
    library.PQerrorMessage.restype = ctypes.c_char_p
    library.PQerrorMessage.argtypes = [ctypes.c_void_p]
    library.PQfinish.restype = None
    library.PQfinish.argtypes = [ctypes.c_void_p]
    library.PQexec.restype = ctypes.c_void_p
    library.PQexec.argtypes = [ctypes.c_void_p, ctypes.c_char_p]
    library.PQresultStatus.restype = ctypes.c_int
    library.PQresultStatus.argtypes = [ctypes.c_void_p]
    library.PQresultErrorMessage.restype = ctypes.c_char_p
    library.PQresultErrorMessage.argtypes = [ctypes.c_void_p]
    library.PQntuples.restype = ctypes.c_int
    library.PQntuples.argtypes = [ctypes.c_void_p]
    library.PQnfields.restype = ctypes.c_int
    library.PQnfields.argtypes = [ctypes.c_void_p]
    library.PQgetvalue.restype = ctypes.c_char_p
    library.PQgetvalue.argtypes = [ctypes.c_void_p, ctypes.c_int, ctypes.c_int]
    library.PQclear.restype = None
    library.PQclear.argtypes = [ctypes.c_void_p]
    return library


def execute(dsn, statement):
    loopback.host_and_keywords(dsn, "this proof reads and writes that server")
    for name in ("PGHOSTADDR", "PGSERVICE", "PGSERVICEFILE"):
        os.environ.pop(name, None)
    library = database_library()
    connection = library.PQconnectdb(dsn.encode("utf-8", "surrogateescape"))
    if not connection:
        print("delivery-intents-db: libpq could not allocate a connection", file=sys.stderr)
        return 2
    try:
        if library.PQstatus(connection) != CONNECTION_OK:
            sys.stderr.buffer.write(library.PQerrorMessage(connection))
            return 2
        result = library.PQexec(connection, statement.encode("utf-8", "surrogateescape"))
        if not result:
            sys.stderr.buffer.write(library.PQerrorMessage(connection))
            return 2
        try:
            status = library.PQresultStatus(result)
            if status == PGRES_COMMAND_OK:
                return 0
            if status != PGRES_TUPLES_OK:
                message = library.PQresultErrorMessage(result)
                if message:
                    sys.stderr.buffer.write(message)
                else:
                    print(f"delivery-intents-db: unexpected libpq result status {status}", file=sys.stderr)
                return 1 if library.PQstatus(connection) == CONNECTION_OK else 2
            for row in range(library.PQntuples(result)):
                values = [
                    library.PQgetvalue(result, row, column)
                    for column in range(library.PQnfields(result))
                ]
                sys.stdout.buffer.write(b"|".join(values) + b"\n")
            return 0
        finally:
            library.PQclear(result)
    finally:
        library.PQfinish(connection)


def main(argv):
    if len(argv) != 4 or argv[0] not in ("env", "json") or argv[2] != "-c":
        print("usage: delivery-intents-db.py env NAME -c SQL | json FILE -c SQL", file=sys.stderr)
        return 2
    mode, source, _, statement = argv
    if mode == "env":
        dsn = os.environ.get(source)
        if not dsn:
            print(f"delivery-intents-db: {source} is not set", file=sys.stderr)
            return 1
    else:
        try:
            with open(source, encoding="utf-8") as stream:
                environment = json.load(stream)
        except (OSError, ValueError):
            print("delivery-intents-db: cannot read the Dispatch environment JSON", file=sys.stderr)
            return 1
        if not isinstance(environment, dict) or not isinstance(environment.get("DATABASE_URL"), str):
            print("delivery-intents-db: Dispatch environment JSON holds no DATABASE_URL string", file=sys.stderr)
            return 1
        dsn = environment["DATABASE_URL"]
    try:
        return execute(dsn, statement)
    except loopback.Refusal as error:
        print(f"delivery-intents-db: {error}", file=sys.stderr)
        return 1


if __name__ == "__main__":
    sys.exit(main(sys.argv[1:]))
