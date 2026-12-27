import re


def seconds(text):
    match = re.fullmatch(r"(\d+)([ms])", text)
    if match is None:
        raise ValueError(f"not a duration: {text!r}")
    number, unit = match.groups()
    return int(number) * {"m": 60, "s": 1}[unit]
