import base64, os
raw = bytes([144 | (160 >> 5), (160 & 31) << 3]) + os.urandom(32)
crc = 0
for byte in raw:
    crc ^= byte << 8
    for _ in range(8):
        crc = ((crc << 1) ^ 0x1021) & 0xFFFF if crc & 0x8000 else (crc << 1) & 0xFFFF
print(base64.b32encode(raw + crc.to_bytes(2, "little")).decode().rstrip("="))
