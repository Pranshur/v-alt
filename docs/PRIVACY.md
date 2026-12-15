# Privacy

- **Only your devices.** V-alt listens on the Pi alone and is reached through [Tailscale](https://tailscale.com), so
  there is no port open on your router and no password to guess: it knows you by your Tailscale login.
- **Your family, separately.** Give people their own space with a storage limit. You see how much they use, never
  what they keep.
- **Nothing leaves without a reason.** The few things that do (film posters, subtitles, casting) are listed
  [below](#what-leaves-your-nas), and none of them are your files.
- **Small and sturdy.** Built for a Raspberry Pi 2 with one USB drive. It sleeps the drive when idle, works when the
  drive is unplugged, and tidies up after a power cut.

## What leaves your NAS

V-alt keeps your files on your drive. These go out, and only when the feature is used:

- **TMDB** (film and series details and posters): each browser that opens Media asks TMDB directly, with the
  owner's TMDB key and the names of titles shown. TMDB sees those devices' IP addresses.
- **OpenSubtitles.com** (subtitles): the Pi sends a film's name and a hash of its file, with the owner's key.
- **Google** (casting): the Cast button loads Google's Cast script in the browser; the Android app includes
  Google's Cast library. A film cast to a TV is fetched by the TV from your NAS.
- **YouTube** (trailers): only when you tap Trailer, which opens YouTube.
- **Tailscale**: all access goes through your tailnet; share links you make go through Tailscale Funnel.
- **Updates**: on the schedule you pick on the NAS page, the Pi fetches V-alt's newest release from GitHub (and
  its Android app), and its system's security updates (apt). Phones get the app from your NAS, not from the
  internet.
