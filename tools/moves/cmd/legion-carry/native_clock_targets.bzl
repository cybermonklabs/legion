"""The Go targets the native clock move reaches in the pinned carried tree, as NativeClockCarry derives them (native-clock-pin.sh writes this file)."""

NATIVE_CLOCK_TARGETS = [
    "@native_clock_carried//internal/clock:clock",
]
