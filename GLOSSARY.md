# Glossary

**NAS**: the Raspberry Pi with its drive, running V-alt. Phones and TVs reach it over Tailscale.

**The NAS is away**: V-alt can't be asked right now. Tailscale is off, the NAS is restarting or turned off, its
drive isn't in yet, or it's too slow to answer. Being away is not the NAS saying no. While it's away, V-alt keeps
what it last showed and reconnects by itself when the NAS answers again; nobody has to reopen the app.
_Avoid_: offline (that's the phone's own network), down, error.

**Job**: something the NAS does that takes longer than one answer: a restore, a backup, ejecting or mounting the
drive, turning off, making a film ready for an older Chromecast, learning a remote's button. V-alt starts a job, then
waits on it until the NAS says it's done or failed, or says it doesn't know the job. It never waits forever: after a
while it says the job is taking long, and the NAS carries on with it.
_Avoid_: task, request (a request is one question to the NAS), process.

**Plays everywhere**: a film or episode plays as it is in browsers, on iPhones and in V-alt's app, with no VLC
needed: an MP4 whose picture is H.264 (or HEVC stored the way Apple reads it) and whose sound is AAC or MP3. Older
Chromecast devices are stricter: they also need the picture in 8-bit H.264, which is told apart as **ready for a
Chromecast**.
_Avoid_: compatible, supported, converted.

**Repackaging**: writing a video again so it plays everywhere, keeping its picture as it is and changing only its
packaging, its sound (to AAC) or how its HEVC is labelled. The Pi does it in minutes. A picture in anything else
can't be repackaged; it needs re-encoding, which only a faster computer (the Mac helper) does.
_Avoid_: converting (when only repackaging is meant), transcoding.

**Move**: something on the drive now being somewhere else, or gone (trashed, or put in Private). Everything that
names a file by its path (stars, where it was left, shares, share links) follows each move. A move is told with
where the thing really went, never where it was meant to go.
_Avoid_: rename event, path change.

**Helper**: a device that makes films' pictures again for the NAS, because the Pi can't: the Mac, or a phone or
Android TV lent to the NAS by someone with the library. A lent device converts on Wi-Fi at 75% battery or more,
whether in use or charging or not, or while plugged in above its person's battery floor; never on mobile data.
_Avoid_: worker, lender (for the device).

**Hand-out**: one film given to one helper to make its picture again. A film is handed to one helper at a time, and a
hand-out holds while the helper keeps in touch, through anything the NAS goes through (a restart, an update). Once
the picture is back, the NAS finishes the film by adding its sound.
_Avoid_: claim, job (a job is the NAS's own work).

**What a video needs**: one answer per video, from its format: nothing; repackaging (the Pi); or re-encoding (a
helper), when an older Chromecast can't show its picture. Re-encoding makes it play everywhere too.
