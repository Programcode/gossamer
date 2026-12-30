# Gossamer

A self-hosted proxy that makes the web smaller and faster. It runs at home, your phone connects to it over WireGuard, and pages arrive with their pictures, video, fonts and code already slimmed down.

It is a from-scratch take on [Arachnidium](https://github.com/p2r3/Arachnidium) by PortalRunner, from the video [The Internet is Bloated](https://youtu.be/S0G93hER8rI). The idea is theirs; no code is shared.

## Results

Eleven real pages, recorded once and replayed to both proxies on a simulated phone and mobile link. Medians of three runs, summed over all pages. Arachnidium ran unmodified at its default settings, except that it listened as a plain HTTP proxy.

| | No proxy | Arachnidium | Gossamer | Against Arachnidium |
|---|---|---|---|---|
| Data, first visit | 149.2 MB | 48.2 MB | 30.6 MB | 1.6x less |
| Data, repeat visit | 13.5 MB | 3.5 MB | 2.8 MB | 1.2x less |
| First paint | 11.5 s | 45.7 s | 12.7 s | 3.6x faster |
| First paint, repeat visit (10 pages) | 4.9 s | 31.4 s | 3.5 s | 8.9x faster |
| Page loaded | 56.7 s | 100.5 s | 39.7 s | 2.5x faster |
| Proxy CPU | | 166 s | 54 s | 3.1x less |
| Proxy peak memory, average | | 738 MB | 251 MB | 2.9x less |
| Images shown | 438 | 311 | 422 | |

Pages that break load less, which flatters a total. Arachnidium left Wired blank and showed 4 of 47 images on the New York Times. Nearly all images Gossamer didn't show are on AP News; those checked were carousel slides and a footer logo waiting to be scrolled to, and an icon from a prompt that no longer appears.

Tap to play accounts for part of the lead: without it Gossamer sent 34 MB and used 91 s of CPU, measured on an earlier version. Both proxies send AVIF, so photos can't differ much in size. On 70 of them, scored with SSIMULACRA2 at display size, Gossamer's were 15% smaller with a median of 62 against 57, and the worst tenth scored 51 against 38. The score's reference is scaled with the same Lanczos filter Gossamer uses, which favours it somewhat.

[compy](https://github.com/barnacs/compy), an older proxy written in Go, went through the same test on another machine, next to Gossamer: 102 MB against 31 MB on a first visit, and 51.6 s against 37.3 s until pages had loaded. It is far lighter to run, with a quarter of the CPU time and memory. At the same SSIMULACRA2 score, Gossamer's pictures are 39% smaller than compy's and than those of [bandwidth-hero-proxy](https://github.com/ayastreb/bandwidth-hero-proxy), at their default qualities.

Where it doesn't win: Wired, Wikipedia and GitHub are about even on data, a first visit paints slightly later than with no proxy at all, and blocking The Guardian's tracker leaves errors in its console that a reader never sees.

## What it does

- **Pictures** are sent at the exact size the page shows them. Chrome reports that size through a client hint, which Gossamer requests for every image on the page. Photos become AVIF, flat graphics lossless WebP, and GIFs AVIF video. Pictures pasted into scripts as base64 are found and shrunk too.
- **Video**: short clips are re-encoded (needs `ffmpeg`), and HLS and DASH players are offered nothing taller than 480p. HLS segments are converted one at a time, so only what is watched costs anything.
- **Silent clips that start by themselves** wait for a tap and show a still picture until then. Clips with sound, and sites where video is the point, are left alone.
- **Fonts** lose hinting, which phones don't use, and alphabets that neither the page nor its reader uses.
- **Text** is streamed through brotli. The page starts to appear while the rest is still on its way.
- **Ads and trackers** are blocked by domain (DNS and TLS) and by EasyList and EasyPrivacy rules. Google Tag Manager is replaced by a few bytes that answer its callbacks.
- **reCAPTCHA** (340 KB) loads when a page uses it, not before.
- **Service workers** are declined, because sites use them to download themselves a second time. This turns off offline mode and web push. There is a switch, and a list of web apps that are exempt.
- **Page resources** are fetched ahead with the browser's own headers, so the trip to the site is over when the phone asks.

It tries hard not to break pages. One small script is added, for tap to play, and turning that off means nothing is. Scripts with integrity hashes keep their exact bytes, framework markers in HTML stay, downloads are never touched, and any file that would not get smaller is passed on as it was. Apps that pin certificates are noticed the first time they refuse, and pass through untouched after that.

## Run it

With Docker, on x86 or ARM such as a Raspberry Pi:

```sh
docker run -d --name gossamer --restart unless-stopped \
  -p 51820:51820/udp -p 127.0.0.1:8088:8088 -v gossamer:/data ghcr.io/programcode/gossamer
```

To build the image yourself, run `docker build -t gossamer .` first. It compiles the codecs, which takes about four minutes on a PC and half an hour on a Raspberry Pi 5 with 2 GB to spare.

From source, with Go 1.26, CMake, Ninja, NASM and a C++ compiler:

```sh
native/build-deps.sh   # builds the codecs, a few minutes, once
go build -o gossamer . && ./gossamer
```

Then:

1. Open <http://localhost:8088> on the server.
2. Forward UDP port 51820 on your router to the server. Your public address is detected; set `endpoint` in `config.json` if you use a domain name.
3. Press **Connect a phone**, give each phone its own number, and scan the code with the WireGuard app ([Android](https://play.google.com/store/apps/details?id=com.wireguard.android), [iOS](https://apps.apple.com/us/app/wireguard/id1441195209)).
4. With the tunnel on, open `http://gossamer.internal` on the phone, download the certificate and install it as a CA certificate. On iOS, also enable it under Settings → General → About → Certificate Trust Settings.

Firefox for Android ignores user certificates unless you allow them in its hidden settings. Chrome uses them.

WireGuard runs inside the program, so it needs no root, no kernel module and no firewall rules. If you already have a way home, such as Tailscale, use the plain HTTP proxy on port 8080 instead. It listens on localhost; set `listen` in `config.json` to change that, and don't open it to the internet.

## Security

Gossamer decrypts your traffic in order to shrink it. That makes the server as sensitive as the phone.

- The data folder (`~/.config/gossamer`, or `/data` in Docker) holds the private key of the certificate your phone trusts. Anyone who has it can read that phone's traffic. Files are readable by your user only; keep it that way, and out of shared backups.
- The dashboard shows a QR code with the phone's private key. It listens on localhost. Devices in the tunnel can see the statistics and the certificate, never the keys or settings.
- Connections to sites are verified as usual, and pages can't use the proxy to reach services on the server. If your own devices should, for example because your NAS runs there too, set `allow_server`. Inside Docker, Gossamer can't know the server's address on your network, so services there stay reachable, as they are for anything else in your home.
- Found a hole? Please report it privately, under Security → Report a vulnerability on GitHub.
- Add banks and anything else you would rather keep end to end to `bypass` in `config.json`.

## Settings

The dashboard covers the common ones. `config.json` in the data folder has the rest, such as `bypass`, `offline_hosts`, `filters`, `rules` and `endpoint`. Restart Gossamer after editing it.

| Setting | Default | |
|---|---|---|
| `image_quality` | 36 | 36 looks sharp on a phone; 60 is hard to tell from the original |
| `max_dpr` | 3 | pixels sent per CSS pixel; 2 saves more and looks softer |
| `video_height` | 480 | 0 leaves video alone, and saves most of the CPU |
| `max_compression` | off | about 7% smaller scripts, seconds slower on large pages |
| `tap_to_play` | on | `autoplay_hosts` lists the sites that may play by themselves |
| `offline` | off | lets sites install service workers |

## Limits

- Browsers gain the most. Most Android apps don't accept user-installed certificates, and some iOS apps pin their own, so their traffic passes through as it is.
- Re-encoding video is the expensive part. A machine that can't keep up stops trying for ten minutes and sends originals.
- Pictures that a script loads on its own, and most pictures on iPhones, are fitted to the screen's width. A script that cuts one up by pixels can go wrong, and one that adds a `srcset` without a width may show the picture a little smaller.
- Clips with sound are never held back, and a clip that lies under a link can't be tapped, because the link wins.
- Some sites distrust connections that don't come straight from a browser.

## Benchmark

`bench/` records real pages once and replays them to each proxy inside containers without internet access. A headless Chrome acts as a phone (412×915 at 2.6x) behind a simulated 10 Mbit, 60 ms link that counts every byte. As in the video, it loads the page, scrolls to the bottom and back up.

```sh
cd bench && npm i && ./image.sh && ./lists.sh && CGO_ENABLED=0 go build -o out/ ./cmd/...
node record.mjs nytimes 9100 && node complete.mjs nytimes   # once per site in sites.json
ARACHNIDIUM=/path/to/Arachnidium node run.mjs --runs 3 --repeat --jobs 3   # or COMPY=/path/to/compy ... --modes compy,gossamer
node report.mjs out/results.json
```

Recordings are other people's pages, so they aren't in the repository. `tools/same.py` compares both pipelines on identical responses, `quality.py` scores pictures, `tap.sh` tests tap to play, and `live.mjs` checks real sites on the real internet.
