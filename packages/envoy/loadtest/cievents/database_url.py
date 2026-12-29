import os
import re
import sys
from urllib.parse import unquote


def in_database(url, name):
    for part in re.split("[?&]", url)[1:]:
        if unquote(part.partition("=")[0]).strip() == "dbname":
            raise ValueError("its query holds dbname, which overrides the path; name the database in the path alone")
    return re.sub(r"^(\w+://(?:[^/@]*@)?[^/?]*)(?:/[^?]*)?", lambda m: f"{m[1]}/{name}", url, count=1)


if __name__ == "__main__":
    try:
        print(in_database(os.environ["URL"], sys.argv[1]))
    except ValueError as refused:
        sys.exit(f"{sys.argv[0]}: {refused} (the URL is not printed)")
