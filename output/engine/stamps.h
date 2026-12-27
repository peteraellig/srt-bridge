// The time stamps in MPEG-TS have 33 bits and start again at 0 every 26.5 hours. One line for picture and sound of a
// signal goes on over that: every stamp is placed next to the newest one, so both change over together (1.0.15).
// A real jump of the source (new start, another clock) stays a jump.
#pragma once
#include <cstdint>

class StampLine {
    static constexpr int64_t span = 1LL << 33;
    int64_t last = -1;
public:
    // pts: 0 .. 2^33-1. Returns 90 kHz units, never negative.
    int64_t place(int64_t pts) {
        if (last < 0) return last = pts;
        int64_t distance = (pts - last) % span;
        if (distance < 0) distance += span;
        if (distance >= span / 2) distance -= span;
        last += distance;
        if (last < 0) last += span;
        return last;
    }
};
