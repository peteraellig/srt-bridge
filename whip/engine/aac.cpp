// srt_bridge_aac.exe: turns the Opus sound of a WHIP sender into AAC (ADTS) for the MPEG-TS stream.
// Started by srt-bridge-whip.exe, which talks to it over stdin and stdout (binary, little endian).
//
// stdin, one record after the other:
//   u8 kind, i64 pts (48 kHz samples), u32 len, len bytes
//   kind 1 = Opus packet, kind 2 = lost packet (len = missing samples, no bytes follow), kind 3 = new sender (reset)
// stdout, one record per AAC frame:
//   i64 pts (48 kHz samples, first sample of the frame), u32 len, len bytes ADTS
// stderr: one JSON line at the start ({"ready":...}), then messages for the log.
//
// AAC-LC stereo 48 kHz with FFmpeg's own encoder (small sound-only build, LGPL 2.1, see
// third_party\ffmpeg-audio). The delay of the encoder (initial_padding, one frame) is taken
// off the timestamps, so sound and picture stay together.
extern "C" {
#include <libavcodec/avcodec.h>
#include <libavutil/channel_layout.h>
#include <libavutil/log.h>
}
#include "opus.h"
#include <cstdint>
#include <cstdio>
#include <cstdlib>
#include <cstring>
#include <fcntl.h>
#include <io.h>
#include <vector>

static const int kRate = 48000;
static const int kChannels = 2;
static const int kMaxOpusSamples = 5760; // 120 ms, the longest Opus packet

static bool readAll(void* buf, size_t n) {
    return n == 0 || fread(buf, 1, n, stdin) == n;
}

struct Encoder {
    AVCodecContext* ctx = nullptr;
    AVFrame* pcm = nullptr;
    AVPacket* packet = nullptr;
    int filled = 0; // samples waiting in pcm
    int delay = 0;
    int frame = 1024;
    int bitrate = 192000;

    bool open() {
        close();
        const AVCodec* codec = avcodec_find_encoder(AV_CODEC_ID_AAC);
        ctx = codec ? avcodec_alloc_context3(codec) : nullptr;
        pcm = av_frame_alloc();
        packet = av_packet_alloc();
        if (!ctx || !pcm || !packet) return false;
        ctx->sample_fmt = AV_SAMPLE_FMT_FLTP;
        ctx->sample_rate = kRate;
        ctx->bit_rate = bitrate;
        ctx->time_base = AVRational{1, kRate};
        ctx->thread_count = 1;
        av_channel_layout_default(&ctx->ch_layout, kChannels);
        if (avcodec_open2(ctx, codec, nullptr) < 0) return false;
        delay = ctx->initial_padding;
        frame = ctx->frame_size;
        pcm->format = AV_SAMPLE_FMT_FLTP;
        pcm->sample_rate = kRate;
        pcm->nb_samples = frame;
        av_channel_layout_default(&pcm->ch_layout, kChannels);
        return av_frame_get_buffer(pcm, 0) >= 0;
    }
    void close() {
        av_packet_free(&packet);
        av_frame_free(&pcm);
        avcodec_free_context(&ctx);
        filled = 0;
    }
};

struct State {
    OpusDecoder* dec = nullptr;
    Encoder enc;
    bool started = false;
    int64_t basePts = 0;   // pts of the first sample fed to the encoder since the last reset
    int64_t fed = 0;       // samples (per channel) fed since basePts
    int64_t frames = 0;    // AAC frames written since basePts
};

static void writeFrame(State& s, const uint8_t* data, uint32_t len) {
    int64_t pts = s.basePts + s.frames * s.enc.frame - s.enc.delay;
    s.frames++;
    // ADTS header: MPEG-4, AAC-LC, 48 kHz (index 3), stereo, no CRC, one block per frame.
    const uint32_t full = len + 7;
    const uint8_t adts[7] = {0xFF, 0xF1, (1 << 6) | (3 << 2), (uint8_t)((kChannels << 6) | (full >> 11)),
                             (uint8_t)(full >> 3), (uint8_t)((full << 5) | 0x1F), 0xFC};
    fwrite(&pts, 8, 1, stdout);
    fwrite(&full, 4, 1, stdout);
    fwrite(adts, 1, sizeof(adts), stdout);
    fwrite(data, 1, len, stdout);
    fflush(stdout);
}

// feed gives interleaved 16-bit stereo samples to the encoder and writes every finished frame.
static bool feed(State& s, const int16_t* pcm, int samples) {
    Encoder& e = s.enc;
    int offset = 0;
    while (offset < samples) {
        if (e.filled == 0 && av_frame_make_writable(e.pcm) < 0) return false; // the encoder may still hold the last one
        int n = e.frame - e.filled;
        if (n > samples - offset) n = samples - offset;
        for (int c = 0; c < kChannels; c++) {
            float* to = (float*)e.pcm->data[c] + e.filled;
            for (int i = 0; i < n; i++) to[i] = pcm[(offset + i) * kChannels + c] / 32768.0f;
        }
        e.filled += n;
        offset += n;
        if (e.filled < e.frame) break;
        e.filled = 0;
        int err = avcodec_send_frame(e.ctx, e.pcm);
        while (err >= 0) {
            err = avcodec_receive_packet(e.ctx, e.packet);
            if (err < 0) break;
            writeFrame(s, e.packet->data, (uint32_t)e.packet->size);
            av_packet_unref(e.packet);
        }
        if (err != AVERROR(EAGAIN)) {
            fprintf(stderr, "AAC encoder error %d\n", err);
            return false;
        }
    }
    s.fed += samples;
    return true;
}

static bool reset(State& s, int64_t pts) {
    if (!s.enc.open()) {
        fprintf(stderr, "AAC encoder could not be opened\n");
        return false;
    }
    opus_decoder_ctl(s.dec, OPUS_RESET_STATE);
    s.started = true;
    s.basePts = pts;
    s.fed = 0;
    s.frames = 0;
    return true;
}

int main(int argc, char** argv) {
    _setmode(_fileno(stdin), _O_BINARY);
    _setmode(_fileno(stdout), _O_BINARY);
    av_log_set_level(AV_LOG_QUIET); // stderr belongs to the messages above
    State s;
    for (int i = 1; i + 1 < argc; i++) {
        if (!strcmp(argv[i], "--bitrate")) s.enc.bitrate = atoi(argv[i + 1]);
    }
    if (s.enc.bitrate < 64000 || s.enc.bitrate > 320000) s.enc.bitrate = 192000;
    int err = 0;
    s.dec = opus_decoder_create(kRate, kChannels, &err);
    if (!s.dec || err != OPUS_OK || !s.enc.open()) {
        fprintf(stderr, "{\"ready\":false,\"error\":\"codec could not be opened\"}\n");
        return 1;
    }
    fprintf(stderr, "{\"ready\":true,\"delay\":%d,\"frame\":%d,\"bitrate\":%d,\"opus\":\"%s\"}\n", s.enc.delay, s.enc.frame, s.enc.bitrate, opus_get_version_string());
    fflush(stderr);

    std::vector<int16_t> pcm(kMaxOpusSamples * kChannels);
    std::vector<uint8_t> packet;
    for (;;) {
        uint8_t kind;
        int64_t pts;
        uint32_t len;
        if (!readAll(&kind, 1) || !readAll(&pts, 8) || !readAll(&len, 4)) break; // pipe closed: the end
        if (kind == 1) {
            if (len > 4000) return 2;
            packet.resize(len);
            if (!readAll(packet.data(), len)) break;
        }
        if (kind == 3) {
            s.started = false;
            continue;
        }
        if (!s.started && !reset(s, pts)) return 3;
        // Where this packet belongs on the timeline of the encoder.
        int64_t expect = s.basePts + s.fed;
        int64_t gap = pts - expect;
        if (gap > kRate || gap < -kRate / 10) {
            // More than a second missing, or far too early: start again from here.
            if (!reset(s, pts)) return 3;
            gap = 0;
        }
        while (gap > 0) { // a hole the sender did not tell about: filled with silence, the timeline stays
            int n = gap > kMaxOpusSamples ? kMaxOpusSamples : (int)gap;
            std::fill(pcm.begin(), pcm.begin() + n * kChannels, (int16_t)0);
            if (!feed(s, pcm.data(), n)) return 4;
            gap -= n;
        }
        int samples = 0;
        if (kind == 1) {
            samples = opus_decode(s.dec, packet.data(), (opus_int32)len, pcm.data(), kMaxOpusSamples, 0);
        } else if (kind == 2) {
            int want = (int)len;
            if (want <= 0 || want > kMaxOpusSamples) want = 960;
            samples = opus_decode(s.dec, nullptr, 0, pcm.data(), want, 0); // packet loss concealment
        }
        if (samples < 0) {
            fprintf(stderr, "Opus decode error %d\n", samples);
            continue;
        }
        int skip = gap < 0 ? (int)(-gap) : 0; // overlaps what was fed already
        if (skip >= samples) continue;
        if (!feed(s, pcm.data() + skip * kChannels, samples - skip)) return 4;
    }
    s.enc.close();
    if (s.dec) opus_decoder_destroy(s.dec);
    return 0;
}
