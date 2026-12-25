# <img src="docs/logo.png" width="48" alt=""> fastvideo SRT Bridge

Bridge relays SRT feeds between Sender and Receiver, so only the Bridge site needs port forwarding.

Visit the [fastvideo SRT website](https://fastvideo.ch/srt.html) for a closer look at all three applications and how they work together.

**Manuals** · [Tally](https://fastvideo.ch/srt-tally.html) · [Talkback](https://fastvideo.ch/srt-talkback.html) · [PTZ](https://fastvideo.ch/srt-ptz.html)

**[Download Bridge 1.0.11 for Windows](https://github.com/peteraellig/srt-bridge/releases/tag/v1.0.11)** · [Bridge for macOS](https://github.com/peteraellig/srt-bridge-macos) · [Setup and technical details](GUIDE.md)

**fastvideo SRT** · [Sender](https://github.com/peteraellig/fastvideo-srt-sender) · [Bridge](https://github.com/peteraellig/srt-bridge/releases/latest) · [Receiver](https://github.com/peteraellig/fastvideo-srt-receiver)

## Changelog · 1.0.11 · 25 December 2026

- The new data channel carries tally, two-way talkback and PTZ commands via VISCA over IP between Sender and Receiver.
- Video uses UDP and the data channel uses TCP on the same port number. PTZ requires version 1.0.8 or later on all three applications.
- Version 1.0.11 matches the latest Sender and Receiver releases. The Bridge software is unchanged from 1.0.10.

[Full changelog](changelog/) · [All releases](https://github.com/peteraellig/srt-bridge/releases)
