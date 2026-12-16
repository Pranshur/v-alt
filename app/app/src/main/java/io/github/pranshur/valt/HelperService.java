package io.github.pranshur.valt;

import android.app.Notification;
import android.app.NotificationChannel;
import android.app.NotificationManager;
import android.app.PendingIntent;
import android.app.Service;
import android.content.BroadcastReceiver;
import android.content.Context;
import android.content.Intent;
import android.content.IntentFilter;
import android.content.pm.ServiceInfo;
import android.net.ConnectivityManager;
import android.net.Network;
import android.net.NetworkCapabilities;
import android.net.Uri;
import android.net.wifi.WifiManager;
import android.os.BatteryManager;
import android.os.Build;
import android.os.IBinder;
import android.os.PowerManager;
import android.media.MediaCodecInfo;
import android.media.MediaCodecList;
import android.media.MediaMetadataRetriever;
import android.os.Handler;
import android.os.HandlerThread;
import android.os.StatFs;
import android.util.Log;

import org.json.JSONObject;
import androidx.annotation.OptIn;
import androidx.media3.common.Effect;
import androidx.media3.common.util.UnstableApi;
import androidx.media3.common.MediaItem;
import androidx.media3.common.MimeTypes;
import androidx.media3.effect.Presentation;
import androidx.media3.transformer.Composition;
import androidx.media3.transformer.DefaultEncoderFactory;
import androidx.media3.transformer.EditedMediaItem;
import androidx.media3.transformer.EditedMediaItemSequence;
import androidx.media3.transformer.Effects;
import androidx.media3.transformer.ExportException;
import androidx.media3.transformer.ExportResult;
import androidx.media3.transformer.ProgressHolder;
import androidx.media3.transformer.Transformer;
import androidx.media3.transformer.VideoEncoderSettings;
import org.videolan.libvlc.LibVLC;
import org.videolan.libvlc.Media;
import org.videolan.libvlc.MediaPlayer;

import java.io.File;
import java.io.FileInputStream;
import java.io.FileOutputStream;
import java.io.IOException;
import java.io.InputStream;
import java.io.OutputStream;
import java.net.HttpURLConnection;
import java.net.URL;
import java.net.URLEncoder;
import java.nio.charset.StandardCharsets;
import java.security.MessageDigest;
import java.util.ArrayList;
import java.util.concurrent.CountDownLatch;
import java.util.concurrent.TimeUnit;

/**
 * This device (a phone, an Android TV) converting films for the NAS (see Lender): it asks for a film, fetches it, makes its picture again as
 * H.264 that an older Chromecast plays (High 4.1, at most 1080p, 8-bit) with the VLC inside the app, and sends the
 * picture back in pieces; the NAS adds the film's own sound and subtitles. A film at a time, for as long as the phone
 * stays on a network that costs nothing: on mobile data it stops at once (what it fetched is kept for next time).
 *
 * It takes a film only when it's idle (Android's job says so), plugged in at or above the battery level its person
 * chose (30 to 50%) or on battery at 75% or more, and only one the NAS reckons it can finish in half an hour, from the
 * speeds the device measured itself (fetching, converting, sending back). That film it finishes, whoever picks the
 * phone up or unplugs it; it waits only while it's warm (and a TV while someone's watching), and stops at Android's
 * low battery. A fetch or a send slower than its person's floor (1 to 1.5 Mbit/s) waits, and carries on once it's quicker again.
 *
 * At home it speaks to the NAS's helpers' port directly over the Wi-Fi; anywhere else, over the tailnet.
 */
@OptIn(markerClass = UnstableApi.class) // Media3 Transformer is marked unstable; its version is pinned
public class HelperService extends Service {
    private static final String TAG = "valt-lend";
    static volatile boolean running;

    private static final String CHANNEL = "lending";
    private static final int ID = 8;
    private static final int PIECE = 16 << 20;
    private static final float WARM = 41f, COOL = 38f; // the battery's °C: waits above WARM until it's back to COOL
    static final int ON_BATTERY = 75;     // %: from here a phone starts a film unplugged
    static final double BUDGET = 30 * 60; // seconds: the most a film may take, by the device's own speeds
    private static final long SLOW_WAIT = 60_000;
    private static final int LOW = 15;    // %: on battery, it stops here whatever

    private volatile boolean stop;
    private volatile HttpURLConnection open; // the transfer going now, cut when the phone must stop
    private PowerManager.WakeLock wake;
    private WifiManager.WifiLock wifi;
    private BroadcastReceiver power;
    private ConnectivityManager.NetworkCallback onNetwork;
    private long lastNote, lastReport;
    private volatile Job current;

    /** Where it speaks to the NAS: base ends in "/"; net is the Wi-Fi when at home; near is said over the tailnet. */
    private static final class Route {
        final String base;
        final Network net;
        final boolean tailnet;

        Route(String base, Network net, boolean tailnet) { this.base = base; this.net = net; this.tailnet = tailnet; }
    }

    /** A film handed out. */
    private static final class Job {
        String path;
        long size, mtime;
        double seconds;
        int rate, height;
    }

    @Override
    public IBinder onBind(Intent i) { return null; }

    @Override
    public void onCreate() {
        super.onCreate();
        NotificationManager nm = getSystemService(NotificationManager.class);
        NotificationChannel ch = new NotificationChannel(CHANNEL, "Helping V-alt", NotificationManager.IMPORTANCE_MIN);
        ch.setShowBadge(false);
        ch.setSound(null, null);
        nm.createNotificationChannel(ch);
        wake = getSystemService(PowerManager.class).newWakeLock(PowerManager.PARTIAL_WAKE_LOCK, "valt:lend");
        wifi = ((WifiManager) getApplicationContext().getSystemService(WIFI_SERVICE)).createWifiLock(WifiManager.WIFI_MODE_FULL_HIGH_PERF, "valt:lend");
        // Unplugged with no film going: nothing more is started (a film going is finished).
        power = new BroadcastReceiver() {
            @Override public void onReceive(Context c, Intent i) { if (current == null && !mayWork()) halt(); }
        };
        registerReceiver(power, new IntentFilter(Intent.ACTION_POWER_DISCONNECTED));
        // Off a free network (Wi-Fi gone, mobile data taking over): every transfer stops at once.
        onNetwork = new ConnectivityManager.NetworkCallback() {
            @Override public void onLost(Network n) { if (!Lender.onFreeNetwork(HelperService.this)) halt(); }
            @Override public void onCapabilitiesChanged(Network n, NetworkCapabilities caps) {
                if (!caps.hasCapability(NetworkCapabilities.NET_CAPABILITY_NOT_METERED)) halt();
            }
        };
        getSystemService(ConnectivityManager.class).registerDefaultNetworkCallback(onNetwork);
    }

    @Override
    public int onStartCommand(Intent intent, int flags, int startId) {
        Notification n = note("Getting ready", -1);
        if (Build.VERSION.SDK_INT >= 29) startForeground(ID, n, ServiceInfo.FOREGROUND_SERVICE_TYPE_DATA_SYNC);
        else startForeground(ID, n);
        if (!running) {
            running = true;
            stop = false;
            new Thread(this::work, "valt-lend").start();
        }
        return START_NOT_STICKY;
    }

    @Override
    public void onDestroy() {
        halt();
        try { unregisterReceiver(power); } catch (Exception ignored) { }
        try { getSystemService(ConnectivityManager.class).unregisterNetworkCallback(onNetwork); } catch (Exception ignored) { }
        super.onDestroy();
    }

    private static double pixels(Job j) { return j.height > 0 ? (double) j.height * j.height / (1080.0 * 1080.0) : 1; }

    private void halt() {
        stop = true;
        HttpURLConnection c = open;
        if (c != null) c.disconnect();
    }

    private void work() {
        wake.acquire(12 * 3600 * 1000L);
        wifi.acquire();
        try {
            while (!stop && mayWork()) {
                if (!one()) break;
            }
        } catch (Exception e) {
            android.util.Log.w("valt", "lending: " + e);
        } finally {
            if (wifi.isHeld()) wifi.release();
            if (wake.isHeld()) wake.release();
            running = false;
            stopForeground(STOP_FOREGROUND_REMOVE);
            stopSelf();
        }
    }

    /** On a network that costs nothing, and plugged in at or above its person's level, or on battery at 75% or more. */
    private boolean mayWork() {
        if (!Lender.onFreeNetwork(this)) return false;
        if (!Lender.hasBattery(this)) return true; // a TV: always on mains
        int level = Lender.battery(this);
        return charging() ? level >= Lender.minBattery(this) : level >= ON_BATTERY;
    }

    private boolean charging() { return getSystemService(BatteryManager.class).isCharging(); }

    /** One film, start to end; false when there's nothing to do or the phone must stop. */
    private boolean one() throws Exception {
        Route r = route();
        Job j = next(r);
        if (j == null) return false;
        current = j;
        try {
            return work(r, j);
        } finally {
            if (stop) release(r, j); // had to stop: the film goes back to the NAS for anyone
            current = null;
        }
    }

    private boolean work(Route r, Job j) throws Exception {
        File dir = workDir();
        String name = sha(j.path + "|" + j.size + "|" + j.mtime);
        File src = new File(dir, name + ".src"), out = new File(dir, name + ".mp4");
        // Only this film's files are kept: anything of an earlier one goes.
        File[] old = dir.listFiles();
        if (old != null) for (File f : old) if (!f.getName().startsWith(name)) f.delete();
        long picture = (long) (j.rate / 8.0 * j.seconds * 1.2);
        long need = (j.size - (src.exists() ? src.length() : 0)) + picture + (200L << 20);
        if (new StatFs(dir.getPath()).getAvailableBytes() < need) {
            note("Not enough space", -1);
            return false;
        }
        if (!fetch(r, j, src)) return false;
        String why = convert(r, j, src, out);
        if (stop) return false;
        if (why != null) {
            failed(r, j, why);
            out.delete();
            src.delete();
            return true;
        }
        if (!send(r, j, out)) return false;
        src.delete();
        out.delete();
        return true;
    }

    /** Where a film and its picture are kept while it works on them. */
    private File workDir() {
        File dir = new File(getExternalCacheDir() != null ? getExternalCacheDir() : getCacheDir(), "lend");
        dir.mkdirs();
        return dir;
    }

    // --- the NAS ---

    /** At home (its helpers' port answers over the Wi-Fi) or anywhere else (the tailnet). */
    private Route route() {
        String lan = Lender.prefs(this).getString("lan", "");
        Network w = wifiNetwork();
        if (!lan.isEmpty() && w != null) {
            try {
                HttpURLConnection c = connect(new Route(lan, w, false), "helper/here", 2000, 3000);
                try {
                    if (c.getResponseCode() == 200) return new Route(lan + "helper/", w, false);
                } finally {
                    c.disconnect();
                }
            } catch (IOException away) {
                // Not at home.
            }
        }
        return new Route(Lender.server(this) + "api/helper/", null, true);
    }

    /** The home network the device is on (Wi-Fi, or a TV's cable), if it costs nothing. */
    private Network wifiNetwork() {
        ConnectivityManager cm = getSystemService(ConnectivityManager.class);
        for (Network n : cm.getAllNetworks()) {
            NetworkCapabilities caps = cm.getNetworkCapabilities(n);
            if (caps != null && (caps.hasTransport(NetworkCapabilities.TRANSPORT_WIFI) || caps.hasTransport(NetworkCapabilities.TRANSPORT_ETHERNET))
                    && caps.hasCapability(NetworkCapabilities.NET_CAPABILITY_NOT_METERED)) return n;
        }
        return null;
    }

    private HttpURLConnection connect(Route r, String path, int connectMs, int readMs) throws IOException {
        if (stop || !Lender.onFreeNetwork(this)) throw new IOException("stopped");
        URL u = new URL(r.base + path);
        HttpURLConnection c = (HttpURLConnection) (r.net != null ? r.net.openConnection(u) : u.openConnection());
        c.setConnectTimeout(connectMs);
        c.setReadTimeout(readMs);
        c.setRequestProperty("Authorization", "Bearer " + Lender.key(this));
        if (r.tailnet) {
            // V-alt's own headers for a change, as its pages send them.
            c.setRequestProperty("X-Vault", "1");
            c.setRequestProperty("Origin", u.getProtocol() + "://" + u.getAuthority());
        }
        open = c;
        return c;
    }

    private String q(Route r, String query) { return r.tailnet ? query + "&near=0" : query; }

    private static String enc(String s) {
        try { return URLEncoder.encode(s, "UTF-8").replace("+", "%20"); } catch (Exception e) { return s; }
    }

    private Job next(Route r) throws Exception {
        // Its free space, so it's only handed a film that fits.
        long room = new StatFs(workDir().getPath()).getAvailableBytes() - (200L << 20);
        if (room <= 0) return null;
        // Only a film it can finish in half an hour, by its own measured speeds, here.
        boolean near = !r.tailnet;
        String ask = "next?room=" + room + (r.tailnet ? "&near=0" : "") + "&budget=" + (int) BUDGET
                + "&down=" + (long) Lender.speed(this, "down", near) + "&up=" + (long) Lender.speed(this, "up", near)
                + "&conv=" + Lender.speed(this, "conv", near) + "&ten=" + (tenBit() ? 1 : 0);
        HttpURLConnection c = connect(r, ask, 8000, 60000);
        try {
            int code = c.getResponseCode();
            if (code == 403) {
                // The NAS doesn't know this phone any more (taken back): it joins again next time the app opens.
                Lender.prefs(this).edit().remove("key").apply();
                return null;
            }
            if (code != 200) return null;
            JSONObject o;
            try (InputStream in = c.getInputStream()) { o = new JSONObject(new String(IO.readAll(in), StandardCharsets.UTF_8)); }
            Job j = new Job();
            j.path = o.getString("path");
            j.size = o.getLong("size");
            j.mtime = o.optLong("mtime");
            j.seconds = o.optDouble("seconds", 0);
            j.rate = o.optInt("rate", 5000000);
            j.height = o.optInt("height", 1080);
            return j.seconds > 0 ? j : null;
        } finally {
            c.disconnect();
        }
    }

    private void report(Route r, Job j, String stage, double done, String paused) {
        // On battery: stop at Android's low battery, whatever.
        if (Lender.hasBattery(this) && !charging() && Lender.battery(this) <= LOW) halt();
        long now = System.currentTimeMillis();
        if (now - lastReport < 10000 && done < 1) return;
        lastReport = now;
        try {
            JSONObject o = new JSONObject().put("path", j.path).put("stage", stage).put("done", done);
            if (paused != null) o.put("paused", true).put("why", paused);
            post(r, "progress", o);
        } catch (Exception ignored) {
            // Only a report.
        }
    }

    private void release(Route r, Job j) {
        try {
            post(r, "release", new JSONObject().put("path", j.path));
        } catch (Exception ignored) {
            // Not reachable: the NAS lets it go by itself after a while.
        }
    }

    private void failed(Route r, Job j, String why) {
        try {
            post(r, "failed", new JSONObject().put("path", j.path).put("why", why));
        } catch (Exception ignored) { }
    }

    private void post(Route r, String what, JSONObject body) throws IOException {
        HttpURLConnection c = connect(r, r.tailnet ? what + "?near=0" : what, 8000, 15000);
        try {
            c.setRequestMethod("POST");
            c.setDoOutput(true);
            c.setRequestProperty("Content-Type", "application/json");
            byte[] b = body.toString().getBytes(StandardCharsets.UTF_8);
            c.setFixedLengthStreamingMode(b.length);
            try (OutputStream o = c.getOutputStream()) { o.write(b); }
            c.getResponseCode();
        } finally {
            c.disconnect();
        }
    }

    // --- fetching ---

    /** The film, into src, carrying on from what's there. */
    private boolean fetch(Route r, Job j, File src) throws Exception {
        long t0 = System.currentTimeMillis(), b0 = src.exists() ? src.length() : 0;
        boolean ok = fetchAll(r, j, src);
        measure("down", !r.tailnet, (src.exists() ? src.length() : 0) - b0, t0);
        return ok;
    }

    /** Notes a transfer's speed, when it was big enough to tell. */
    private void measure(String what, boolean near, long bytes, long since) {
        double secs = (System.currentTimeMillis() - since) / 1000.0;
        if (bytes >= (8 << 20) && secs > 2) Lender.noteSpeed(this, what, near, bytes / secs);
    }

    /** A transfer slower than its person's floor: it waits, then carries on from where it got to. */
    private static final class Slow extends IOException { Slow() { super("slow"); } }

    /** Waits out a slow connection: a minute, then it's tried again. */
    private void waitSlow(Route r, Job j, String stage, double done) throws InterruptedException {
        note("Waiting · slow internet", done);
        report(r, j, stage, done, "slow internet");
        for (long w = 0; w < SLOW_WAIT && !stop; w += 1000) Thread.sleep(1000);
    }

    private boolean fetchAll(Route r, Job j, File src) throws Exception {
        for (int tries = 0; tries < 5 && !stop; tries++) {
            long have = src.exists() ? src.length() : 0;
            if (have == j.size) return true;
            if (have > j.size) { src.delete(); have = 0; }
            try {
                HttpURLConnection c = connect(r, "file?path=" + enc(j.path) + (r.tailnet ? "&near=0" : ""), 10000, 60000);
                try {
                    if (have > 0) c.setRequestProperty("Range", "bytes=" + have + "-");
                    int code = c.getResponseCode();
                    if (code == 200) have = 0; // the whole film after all
                    else if (code != 206) return false;
                    try (InputStream in = c.getInputStream(); OutputStream o = new FileOutputStream(src, have > 0)) {
                        byte[] buf = new byte[256 * 1024];
                        int n;
                        long windowAt = System.currentTimeMillis(), windowBytes = 0;
                        while ((n = in.read(buf)) > 0) {
                            if (stop) return false;
                            o.write(buf, 0, n);
                            have += n;
                            windowBytes += n;
                            long t = System.currentTimeMillis();
                            if (t - windowAt >= 15000) {
                                // Slower than the floor over 15 seconds: it waits, then carries on from here.
                                if (windowBytes / ((t - windowAt) / 1000.0) < Lender.slowFloor(this)) throw new Slow();
                                windowAt = t;
                                windowBytes = 0;
                            }
                            double done = (double) have / j.size;
                            note("Fetching a film", done);
                            report(r, j, "downloading", done, null);
                        }
                    }
                } finally {
                    c.disconnect();
                }
            } catch (Slow slow) {
                tries--; // a slow connection isn't a failure: it waits as long as it takes
                waitSlow(r, j, "downloading", (double) src.length() / j.size);
            } catch (IOException dropped) {
                if (stop) return false;
                Thread.sleep(5000);
            }
        }
        return !stop && src.length() == j.size;
    }

    // --- converting ---

    /** The film's picture, made again as H.264 an older Chromecast plays, into out; null when done, else why not.
     * The phone's video chip does it; VLC (software, 8-bit only, slow) is the fallback for what the chip can't read. */
    private String convert(Route r, Job j, File src, File out) throws Exception {
        String why = chip(r, j, src, out);
        if (why == null || stop) return why;
        Log.w(TAG, "the video chip couldn't convert it (" + why + "); trying VLC");
        return vlc(r, j, src, out);
    }

    /** Through the phone's decoder and encoder (Media3 Transformer): 10-bit and HDR come out 8-bit SDR, at most 1080p. */
    private String chip(Route r, Job j, File src, File out) throws Exception {
        out.delete();
        int w = 0, ht = 0;
        MediaMetadataRetriever mmr = new MediaMetadataRetriever();
        try {
            mmr.setDataSource(src.getPath());
            w = parse(mmr.extractMetadata(MediaMetadataRetriever.METADATA_KEY_VIDEO_WIDTH));
            ht = parse(mmr.extractMetadata(MediaMetadataRetriever.METADATA_KEY_VIDEO_HEIGHT));
        } catch (RuntimeException unreadable) {
            return "the chip can't read it";
        } finally {
            mmr.release();
        }
        if (w <= 0 || ht <= 0) return "no picture size";
        double scale = Math.min(1, Math.min(1920.0 / w, 1080.0 / ht));
        int ow = (int) Math.round(w * scale / 2) * 2, oh = (int) Math.round(ht * scale / 2) * 2;
        HandlerThread thread = new HandlerThread("lend-convert");
        thread.start();
        Handler on = new Handler(thread.getLooper());
        CountDownLatch ended = new CountDownLatch(1);
        final String[] error = {null};
        final Transformer[] t = {null};
        final double[] progress = {0};
        on.post(() -> {
            try {
                VideoEncoderSettings.Builder vs = new VideoEncoderSettings.Builder().setBitrate(Math.max(1_500_000, j.rate));
                if (Build.VERSION.SDK_INT >= 29)
                    vs.setEncodingProfileLevel(MediaCodecInfo.CodecProfileLevel.AVCProfileHigh, MediaCodecInfo.CodecProfileLevel.AVCLevel41);
                Transformer tr = new Transformer.Builder(this)
                        .setLooper(thread.getLooper())
                        .setVideoMimeType(MimeTypes.VIDEO_H264)
                        .setEncoderFactory(new DefaultEncoderFactory.Builder(this)
                                .setRequestedVideoEncoderSettings(vs.build()).setEnableFallback(true).build())
                        .addListener(new Transformer.Listener() {
                            @Override public void onCompleted(Composition c, ExportResult res) { ended.countDown(); }
                            @Override public void onError(Composition c, ExportResult res, ExportException e) {
                                error[0] = e.getErrorCodeName();
                                Log.w(TAG, "chip conversion", e);
                                ended.countDown();
                            }
                        })
                        .build();
                ArrayList<Effect> fx = new ArrayList<>();
                if (scale < 1) fx.add(Presentation.createForWidthAndHeight(ow, oh, Presentation.LAYOUT_SCALE_TO_FIT));
                EditedMediaItem item = new EditedMediaItem.Builder(MediaItem.fromUri(Uri.fromFile(src)))
                        .setRemoveAudio(true)
                        .setEffects(new Effects(new ArrayList<>(), fx))
                        .build();
                Composition c = new Composition.Builder(new EditedMediaItemSequence(item))
                        .setHdrMode(Composition.HDR_MODE_TONE_MAP_HDR_TO_SDR_USING_OPEN_GL)
                        .build();
                t[0] = tr;
                tr.start(c, out.getPath());
            } catch (Throwable e) {
                error[0] = String.valueOf(e.getMessage());
                Log.w(TAG, "chip conversion", e);
                ended.countDown();
            }
        });
        long active = 0;
        ProgressHolder ph = new ProgressHolder();
        try {
            while (!ended.await(2, TimeUnit.SECONDS)) {
                if (stop) return null;
                active += 2000;
                // A TV gives its chip back as soon as someone watches: the film goes back to the NAS for later.
                if (!Lender.hasBattery(this) && getSystemService(PowerManager.class).isInteractive()) {
                    halt();
                    return null;
                }
                on.post(() -> {
                    if (t[0] != null && t[0].getProgress(ph) == Transformer.PROGRESS_STATE_AVAILABLE) progress[0] = ph.progress / 100.0;
                });
                note("Converting a film", progress[0]);
                report(r, j, "converting", progress[0], null);
            }
        } finally {
            on.post(() -> { if (t[0] != null) t[0].cancel(); });
            thread.quitSafely();
        }
        if (error[0] != null) { out.delete(); return error[0]; }
        if (!out.exists() || out.length() < 1024) return "no picture made";
        if (active >= 20000) Lender.noteSpeed(this, "conv", !r.tailnet, j.seconds * pixels(j) / (active / 1000.0));
        return null;
    }

    /** Whether this device's chip decodes 10-bit HEVC (Main 10), as most HEVC films are. */
    private static boolean tenBit() {
        for (MediaCodecInfo info : new MediaCodecList(MediaCodecList.REGULAR_CODECS).getCodecInfos()) {
            if (info.isEncoder()) continue;
            for (String type : info.getSupportedTypes()) {
                if (!type.equalsIgnoreCase(MimeTypes.VIDEO_H265)) continue;
                for (MediaCodecInfo.CodecProfileLevel pl : info.getCapabilitiesForType(type).profileLevels)
                    if (pl.profile == MediaCodecInfo.CodecProfileLevel.HEVCProfileMain10
                            || pl.profile == MediaCodecInfo.CodecProfileLevel.HEVCProfileMain10HDR10) return true;
            }
        }
        return false;
    }

    private static int parse(String s) {
        try { return Integer.parseInt(s); } catch (RuntimeException e) { return 0; }
    }

    /** In software through VLC: 8-bit films only, as libVLC can't bring 10-bit down to what x264 takes. */
    private String vlc(Route r, Job j, File src, File out) throws Exception {
        out.delete();
        int kbps = Math.max(500, j.rate / 1000);
        String sout = "#transcode{vcodec=h264,venc=x264{preset=veryfast,profile=high,level=41,keyint=120,"
                + "vbv-maxrate=" + (kbps * 3 / 2) + ",vbv-bufsize=" + (kbps * 2) + "},vb=" + kbps
                + ",maxwidth=1920,maxheight=1080}"
                + ":std{access=file,mux=mp4,dst=" + out.getPath() + "}";
        ArrayList<String> opts = new ArrayList<>();
        opts.add("--no-stats");
        LibVLC vlc = new LibVLC(this, opts);
        MediaPlayer mp = new MediaPlayer(vlc);
        CountDownLatch ended = new CountDownLatch(1);
        final String[] error = {null};
        mp.setEventListener(ev -> {
            if (ev.type == MediaPlayer.Event.EndReached) ended.countDown();
            if (ev.type == MediaPlayer.Event.EncounteredError) { error[0] = "VLC couldn't convert it"; ended.countDown(); }
        });
        Media m = new Media(vlc, Uri.fromFile(src));
        m.setHWDecoderEnabled(false, false); // decoded in software, so the picture can be handed to the encoder
        m.addOption(":sout=" + sout);
        m.addOption(":no-sout-all");
        m.addOption(":no-audio");
        m.addOption(":no-spu");
        mp.setMedia(m);
        m.release();
        long active = 0, still = 0;
        double last = -1;
        try {
            mp.play();
            boolean paused = false;
            while (!ended.await(2, TimeUnit.SECONDS)) {
                if (stop) return null;
                if (!paused) active += 2000;
                // VLC stuck (a decoder giving up without saying so): two minutes without moving ends it.
                double pos = mp.getPosition();
                still = paused || pos > last ? 0 : still + 2000;
                last = Math.max(last, pos);
                if (still >= 120_000) return "VLC stopped converting it";
                String wait = waitWhy();
                if (wait != null && !paused) { mp.pause(); paused = true; }
                if (wait == null && paused) { mp.play(); paused = false; }
                double done = Math.max(0, Math.min(1, mp.getPosition()));
                note(wait != null ? "Waiting · " + wait : "Converting a film", done);
                report(r, j, "converting", done, wait);
            }
        } finally {
            mp.stop();
            mp.release();
            vlc.release();
        }
        if (error[0] != null) return error[0];
        if (!out.exists() || out.length() < 1024) return "VLC made no picture";
        // How fast this device converts: seconds of 1080p film a second.
        if (active >= 20000) Lender.noteSpeed(this, "conv", !r.tailnet, j.seconds * pixels(j) / (active / 1000.0));
        return null;
    }

    private boolean warm;

    /** Why the conversion waits now: someone's using the phone, or it's warm; null to go on. */
    private String waitWhy() {
        // A film it started goes on to the end, whoever picks the phone up; a TV waits while someone's watching, as
        // converting would make what they watch stutter.
        boolean tv = !Lender.hasBattery(this);
        if (tv) return getSystemService(PowerManager.class).isInteractive() ? "TV on" : null;
        Intent b = registerReceiver(null, new IntentFilter(Intent.ACTION_BATTERY_CHANGED));
        float t = b == null ? 0 : b.getIntExtra(BatteryManager.EXTRA_TEMPERATURE, 0) / 10f;
        if (t >= WARM) warm = true;
        if (t <= COOL) warm = false;
        return warm ? "phone warm" : null;
    }

    // --- sending back ---

    /** The picture, in pieces, carrying on from what the NAS has; true once it has it all. */
    private boolean send(Route r, Job j, File out) throws Exception {
        long t0 = System.currentTimeMillis();
        boolean ok = sendAll(r, j, out);
        if (ok) measure("up", !r.tailnet, out.length(), t0);
        return ok;
    }

    private boolean sendAll(Route r, Job j, File out) throws Exception {
        long size = out.length(), at = 0;
        for (int tries = 0; tries < 8 && !stop; ) {
            int len = (int) Math.min(PIECE, size - at);
            String query = "picture?path=" + enc(j.path) + "&at=" + at + "&size=" + size;
            try {
                long pieceAt = System.currentTimeMillis();
                HttpURLConnection c = connect(r, q(r, query), 10000, 300000);
                try {
                    c.setRequestMethod("PUT");
                    c.setDoOutput(true);
                    c.setFixedLengthStreamingMode(len);
                    try (FileInputStream in = new FileInputStream(out); OutputStream o = c.getOutputStream()) {
                        long skip = at;
                        while (skip > 0) skip -= in.skip(skip);
                        byte[] buf = new byte[256 * 1024];
                        int left = len;
                        while (left > 0) {
                            int n = in.read(buf, 0, Math.min(buf.length, left));
                            if (n <= 0) break;
                            o.write(buf, 0, n);
                            left -= n;
                        }
                    }
                    int code = c.getResponseCode();
                    InputStream in = code < 400 ? c.getInputStream() : c.getErrorStream();
                    JSONObject o = new JSONObject(in == null ? "{}" : new String(IO.readAll(in), StandardCharsets.UTF_8));
                    if (code == 200 && o.optBoolean("done")) {
                        note("Sent", 1);
                        return true;
                    }
                    if (code == 200 || code == 409) {
                        long had = at;
                        at = o.optLong("have", at);
                        double done = (double) at / size;
                        note("Sending back", done);
                        report(r, j, "uploading", done, null);
                        // A piece sent slower than the floor: it waits, then sends the next.
                        double secs = (System.currentTimeMillis() - pieceAt) / 1000.0;
                        if (at - had >= (4 << 20) && (at - had) / secs < Lender.slowFloor(this)) waitSlow(r, j, "uploading", done);
                        continue;
                    }
                    if (code == 422) {
                        // The NAS refused the picture (not right for an older Chromecast): it won't hand the film out again.
                        failed(r, j, o.optString("error", "The NAS refused the picture"));
                        return true;
                    }
                    tries++;
                } finally {
                    c.disconnect();
                }
            } catch (IOException dropped) {
                if (stop) return false;
                tries++;
                Thread.sleep(5000);
            }
        }
        return false;
    }

    // --- the notification Android asks for ---

    private Notification note(String what, double done) {
        long now = System.currentTimeMillis();
        Notification.Builder b = new Notification.Builder(this, CHANNEL)
                .setSmallIcon(R.drawable.ic_bell)
                .setContentTitle("Helping V-alt")
                .setContentText(done >= 0 ? what + " · " + (int) (done * 100) + "%" : what)
                .setOngoing(true)
                .setOnlyAlertOnce(true)
                .setContentIntent(PendingIntent.getActivity(this, 0, new Intent(this, MainActivity.class), PendingIntent.FLAG_IMMUTABLE));
        if (done >= 0) b.setProgress(100, (int) (done * 100), false);
        Notification n = b.build();
        if (now - lastNote > 3000 || done < 0 || done >= 1) {
            lastNote = now;
            getSystemService(NotificationManager.class).notify(ID, n);
        }
        return n;
    }

    private static String sha(String s) throws Exception {
        byte[] d = MessageDigest.getInstance("SHA-256").digest(s.getBytes(StandardCharsets.UTF_8));
        StringBuilder b = new StringBuilder();
        for (int i = 0; i < 12; i++) b.append(String.format("%02x", d[i]));
        return b.toString();
    }
}
