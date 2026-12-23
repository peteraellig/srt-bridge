// AAC sound (ADTS, as it comes in MPEG-TS) with FFmpeg's own decoder: mono to 7.1, LC, HE-AAC and HE-AAC v2.
// avcodec-62.dll / avutil-60.dll are a small sound-only build (LGPL 2.1), see third_party\ffmpeg-audio.
// The AAC decoder of Windows takes at most 6 channels (measured 2026-11-17), so it is not used.
// Every channel is passed on as it arrives: no downmix, no upmix, no limiter, in WAV channel order.
#pragma once
extern "C" {
#include <libavcodec/avcodec.h>
#include <libavutil/channel_layout.h>
#include <libavutil/log.h>
}
#include <algorithm>
#include <cstdint>
#include <cstring>
#include <stdexcept>
#include <vector>

class AudioDecoder {
    AVCodecContext* context = nullptr;
    AVPacket* packet = nullptr;
    AVFrame* frame = nullptr;
    std::vector<uint8_t> pending; // bytes not decoded yet: a frame may go on in the next PES
    int64_t clock = 0;            // time of the next frame (100 ns)
    std::vector<float> last;      // the last good frame, to cover damaged ones
    int damaged = 0;              // damaged frames in a row

    void release() {
        av_frame_free(&frame);
        av_packet_free(&packet);
        avcodec_free_context(&context);
    }

    // Length of the ADTS frame at p (7 bytes readable), 0 = no valid header.
    static size_t frameLength(const uint8_t* p) {
        if (p[0] != 0xFF || (p[1] & 0xF6) != 0xF0 || ((p[2] >> 2) & 15) > 12) return 0;
        const size_t length = (static_cast<size_t>(p[3] & 3) << 11) | (static_cast<size_t>(p[4]) << 3) | (p[5] >> 5);
        return length > 7 ? length : 0;
    }

public:
    int channels = 0, rate = 0;
    uint64_t errors = 0;

    AudioDecoder() {
        av_log_set_level(AV_LOG_QUIET); // errors are counted here, stderr stays quiet
        const AVCodec* codec = avcodec_find_decoder(AV_CODEC_ID_AAC);
        context = codec ? avcodec_alloc_context3(codec) : nullptr;
        packet = av_packet_alloc();
        frame = av_frame_alloc();
        if (context) context->thread_count = 1;
        if (!context || !packet || !frame || avcodec_open2(context, codec, nullptr) < 0) {
            release();
            throw std::runtime_error("AAC decoder could not start");
        }
    }
    ~AudioDecoder() { release(); }
    AudioDecoder(const AudioDecoder&) = delete;
    AudioDecoder& operator=(const AudioDecoder&) = delete;

    // One PES payload (one or more ADTS frames). onSound(planar float, samples per channel, channels, time, rate).
    template <class F> void decode(const uint8_t* data, size_t size, int64_t time, F&& onSound) {
        // The time of the PES belongs to the first frame that starts in it.
        const size_t carried = pending.size();
        bool timed = false;
        pending.insert(pending.end(), data, data + size);
        size_t at = 0;
        bool lost = false;
        while (pending.size() - at >= 7) {
            const size_t length = frameLength(pending.data() + at);
            // A header inside damaged data looks valid by chance: the next frame has to start right behind it.
            const bool follows = at + length + 7 > pending.size() || frameLength(pending.data() + at + length) != 0;
            if (!length || !follows) {
                if (!lost) ++errors;
                lost = true;
                ++at;
                continue;
            }
            if (at + length > pending.size()) break;
            lost = false;
            if (!timed && at >= carried) { clock = time; timed = true; }
            decodeFrame(pending.data() + at, length, onSound);
            at += length;
        }
        pending.erase(pending.begin(), pending.begin() + static_cast<std::ptrdiff_t>(at));
    }

private:
    template <class F> void decodeFrame(const uint8_t* data, size_t size, F&& onSound) {
        if (av_new_packet(packet, static_cast<int>(size)) < 0) { ++errors; return; } // with the zeroed padding FFmpeg asks for
        std::memcpy(packet->data, data, size);
        const int sent = avcodec_send_packet(context, packet);
        av_packet_unref(packet);
        if (sent < 0) {
            ++errors;
            cover(onSound);
            return;
        }
        while (avcodec_receive_frame(context, frame) >= 0) {
            const int count = frame->nb_samples, from = frame->ch_layout.nb_channels;
            if (count > 0 && from > 0 && frame->sample_rate > 0 && frame->format == AV_SAMPLE_FMT_FLTP) {
                channels = from;
                rate = frame->sample_rate;
                std::vector<float> planar(static_cast<size_t>(count) * channels);
                for (int c = 0; c < channels; ++c) {
                    const float* in = reinterpret_cast<const float*>(frame->extended_data[c]);
                    float* to = planar.data() + static_cast<size_t>(c) * count;
                    // Lossy coding can go a little over full scale; outputs expect -1..1.
                    for (int i = 0; i < count; ++i) to[i] = std::clamp(in[i], -1.0f, 1.0f);
                }
                onSound(planar, count, channels, clock, rate);
                last = std::move(planar);
                damaged = 0;
                clock += static_cast<int64_t>(count) * 10000000 / rate;
            }
            av_frame_unref(frame);
        }
    }

    // A damaged frame leaves no hole: the last good one goes out backwards (so it joins without a jump), faded
    // out within this one frame; further ones in a row are silence. The sound after it stays in its place.
    template <class F> void cover(F&& onSound) {
        if (last.empty() || rate <= 0 || channels <= 0) return;
        const int count = static_cast<int>(last.size()) / channels;
        std::vector<float> planar(last.size());
        if (damaged++ == 0) {
            for (int c = 0; c < channels; ++c) {
                const float* in = last.data() + static_cast<size_t>(c) * count;
                float* to = planar.data() + static_cast<size_t>(c) * count;
                for (int i = 0; i < count; ++i) to[i] = in[count - 1 - i] * (1.0f - static_cast<float>(i) / count);
            }
        }
        onSound(planar, count, channels, clock, rate);
        clock += static_cast<int64_t>(count) * 10000000 / rate;
    }
};
