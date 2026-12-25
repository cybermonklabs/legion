#!/usr/bin/env python3

from contextlib import contextmanager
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
PG_DIAG_SQLSTATE = ord("C")
NOTICE_PROCESSOR = ctypes.CFUNCTYPE(None, ctypes.c_void_p, ctypes.c_char_p)
DISCARD_NOTICE = NOTICE_PROCESSOR(lambda _context, _message: None)


def database_library():
    library = loopback.libpq()
    library.PQconnectdb.restype = ctypes.c_void_p
    library.PQconnectdb.argtypes = [ctypes.c_char_p]
    library.PQstatus.restype = ctypes.c_int
    library.PQstatus.argtypes = [ctypes.c_void_p]
    library.PQfinish.restype = None
    library.PQfinish.argtypes = [ctypes.c_void_p]
    library.PQexec.restype = ctypes.c_void_p
    library.PQexec.argtypes = [ctypes.c_void_p, ctypes.c_char_p]
    library.PQresultStatus.restype = ctypes.c_int
    library.PQresultStatus.argtypes = [ctypes.c_void_p]
    library.PQresultErrorField.restype = ctypes.c_char_p
    library.PQresultErrorField.argtypes = [ctypes.c_void_p, ctypes.c_int]
    library.PQsetNoticeProcessor.restype = ctypes.c_void_p
    library.PQsetNoticeProcessor.argtypes = [ctypes.c_void_p, NOTICE_PROCESSOR, ctypes.c_void_p]
    library.PQntuples.restype = ctypes.c_int
    library.PQntuples.argtypes = [ctypes.c_void_p]
    library.PQnfields.restype = ctypes.c_int
    library.PQnfields.argtypes = [ctypes.c_void_p]
    library.PQgetvalue.restype = ctypes.c_char_p
    library.PQgetvalue.argtypes = [ctypes.c_void_p, ctypes.c_int, ctypes.c_int]
    library.PQclear.restype = None
    library.PQclear.argtypes = [ctypes.c_void_p]
    return library


@contextmanager
def suppress_libpq_stderr():
    sys.stderr.flush()
    inheritable = os.get_inheritable(2)
    saved = os.dup(2)
    try:
        with open(os.devnull, "wb") as sink:
            os.dup2(sink.fileno(), 2, inheritable=inheritable)
            try:
                yield
            finally:
                os.dup2(saved, 2, inheritable=inheritable)
    finally:
        os.close(saved)


def execute(dsn, statement):
    loopback.host_and_keywords(dsn, "this proof reads and writes that server")
    for name in ("PGHOSTADDR", "PGSERVICE", "PGSERVICEFILE"):
        os.environ.pop(name, None)
    library = database_library()
    with suppress_libpq_stderr():
        connection = library.PQconnectdb(dsn.encode("utf-8", "surrogateescape"))
    if not connection:
        print("delivery-intents-db: libpq could not allocate a connection", file=sys.stderr)
        return 2
    try:
        library.PQsetNoticeProcessor(connection, DISCARD_NOTICE, None)
        if library.PQstatus(connection) != CONNECTION_OK:
            print("delivery-intents-db: connection failed before SQL execution", file=sys.stderr)
            return 2
        with suppress_libpq_stderr():
            result = library.PQexec(connection, statement.encode("utf-8", "surrogateescape"))
        if not result:
            print("delivery-intents-db: connection failed during SQL execution", file=sys.stderr)
            return 2
        try:
            status = library.PQresultStatus(result)
            if status == PGRES_COMMAND_OK:
                return 0
            if status != PGRES_TUPLES_OK:
                if library.PQstatus(connection) != CONNECTION_OK:
                    print("delivery-intents-db: connection failed during SQL execution", file=sys.stderr)
                    return 2
                code = library.PQresultErrorField(result, PG_DIAG_SQLSTATE)
                sqlstate = code.decode("ascii") if code and len(code) == 5 and code.isalnum() else "unavailable"
                words = statement.split(None, 1)
                operation = words[0].upper() if words else ""
                if operation not in ("CREATE", "DROP", "SELECT", "INSERT", "UPDATE", "DELETE", "WITH", "DO"):
                    operation = "SQL"
                print(f"delivery-intents-db: {operation} failed (SQLSTATE {sqlstate})", file=sys.stderr)
                return 1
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
            print("delivery-intents-db: connection input is missing or empty", file=sys.stderr)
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
    except loopback.Refusal:
        print(
            "delivery-intents-db: connection input refused."
            " Use an explicit loopback host without hostaddr or service and check the libpq configuration",
            file=sys.stderr,
        )
        return 1


if __name__ == "__main__":
    sys.exit(main(sys.argv[1:]))
