package io.github.pranshur.valt;

import android.app.Activity;
import android.app.Notification;
import android.app.NotificationChannel;
import android.app.NotificationManager;
import android.app.PendingIntent;
import android.app.Service;
import android.app.job.JobInfo;
import android.app.job.JobParameters;
import android.app.job.JobScheduler;
import android.app.job.JobService;
import android.content.BroadcastReceiver;
import android.content.ComponentName;
import android.content.Context;
import android.content.Intent;
import android.content.IntentFilter;
import android.content.SharedPreferences;
import android.content.pm.ServiceInfo;
import android.media.MediaCodecInfo;
import android.media.MediaCodecList;
import android.media.MediaMetadataRetriever;
import android.net.ConnectivityManager;
import android.net.Network;
import android.net.NetworkCapabilities;
import android.net.Uri;
import android.net.wifi.WifiManager;
import android.os.BatteryManager;
import android.os.Build;
import android.os.Handler;
import android.os.HandlerThread;
import android.os.IBinder;
import android.os.PowerManager;
import android.os.StatFs;
import android.provider.Settings;
import android.util.Log;
import androidx.annotation.OptIn;
import androidx.media3.common.Effect;
import androidx.media3.common.MediaItem;
import androidx.media3.common.MimeTypes;
import androidx.media3.common.util.UnstableApi;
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
import io.github.pranshur.valt.MainActivity.IO;
import io.github.pranshur.valt.MainActivity.VaultApi;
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
import org.json.JSONObject;
import org.videolan.libvlc.LibVLC;
import org.videolan.libvlc.Media;
import org.videolan.libvlc.MediaPlayer;


/**
 * This device, lent to the NAS: everyone with the film and series library lends their phones and Android TVs, which
 * convert films an older Chromecast can't play. When is the person's rule, written once, in rule(): on a network that
 * costs nothing (never mobile data), at 75% battery or more whether it's in use or charging or not, or plugged in
 * above its person's floor; a TV always. The NAS gives a device a key when it joins; the conversion itself is
 * HelperService's, started when the app opens and every 15 minutes by HelperJob, whenever the rule says so.
 */
public final class Lending {
    static final String TAG = "valt-lend";
    private Lending() { }

    private static final int JOB = 13, OLD_JOB = 12; // 12 waited for Android's deep idle, which a phone in use never reaches
    private static final long DAY = 24 * 3600 * 1000L;

    static SharedPreferences prefs(Context c) { return c.getSharedPreferences("lender", Context.MODE_PRIVATE); }

    static String key(Context c) { return prefs(c).getString("key", ""); }

    static boolean joined(Context c) { return !key(c).isEmpty(); }

    /** Where V-alt is over the tailnet: the app's own address. */
    static String server(Context c) {
        return VaultApi.base(c);
    }

    /** Joins the NAS if it hasn't (at most once a day when the NAS says no: this person hasn't the library), and
     *  keeps the job scheduled. Call it off the main thread, once V-alt has been reached. One at a time: V-alt opening
     *  calls it from several places at once, and joins that cross would lend this device to the NAS several times. */
    static synchronized void ensure(Context c) {
        String base = server(c);
        if (base == null || base.isEmpty()) return;
        SharedPreferences p = prefs(c);
        if (!joined(c) && System.currentTimeMillis() - p.getLong("refused", 0) > DAY) {
            try {
                VaultApi.Answer a = VaultApi.post(base + "api/helpers/join",
                        new JSONObject().put("device", deviceName(c)).put("install", installId(c)).toString(), 8000, 15000);
                if (a.ok()) {
                    Log.i(TAG, "[join] this device is lent to the NAS");
                    JSONObject j = new JSONObject(a.body);
                    p.edit().putString("key", j.getString("key")).putString("id", j.optString("id"))
                            .putString("lan", j.optString("lan")).putString("for", base).apply();
                } else {
                    Log.i(TAG, "[join] the NAS said no (" + a.code + "): asked again tomorrow");
                    p.edit().putLong("refused", System.currentTimeMillis()).apply();
                }
            } catch (Exception away) {
                // Not reachable now: tried again next time the app reaches V-alt.
                Log.i(TAG, "[join] V-alt not reachable: " + away);
            }
        }
        if (joined(c)) {
            refreshHome(c);
            schedule(c);
            startIfAllowed(c);
        }
    }

    /** What the rule allows: beginning a film, only finishing the one going, or stopping now. */
    enum Go { START, FINISH, STOP }

    static final int ON_BATTERY = 75; // %: from here a device converts unplugged, in use or not
    static final int LOW = 15;        // %: unplugged, a film going stops here whatever

    /**
     * The person's rule, the one place it's written. Off a network that costs nothing: stop at once. A TV (no
     * battery): always. Plugged in: begin films at or above its person's floor (30 to 50%), else finish the one going.
     * Unplugged: begin films at 75% or more, used or not; below, finish the one going, down to 15%, then stop.
     */
    static Go rule(boolean freeNetwork, boolean hasBattery, int level, boolean charging, int floor) {
        if (!freeNetwork) return Go.STOP;
        if (!hasBattery) return Go.START;
        if (charging) return level >= floor ? Go.START : Go.FINISH;
        if (level >= ON_BATTERY) return Go.START;
        return level > LOW ? Go.FINISH : Go.STOP;
    }

    /** The rule, on this device now. */
    static Go rule(Context c) {
        boolean battery = hasBattery(c);
        return rule(onFreeNetwork(c), battery, battery ? battery(c) : 100, charging(c), minBattery(c));
    }

    static boolean charging(Context c) { return c.getSystemService(BatteryManager.class).isCharging(); }

    /** Converting may begin now: the rule allows it and, on a TV, nobody's watching. */
    static boolean mayStart(Context c) { return rule(c) == Go.START && tvFree(c); }

    static final long TV_QUIET = 10 * 60 * 1000L;

    /** Whether a TV is free to convert: in standby, or on with nothing playing (no sound from any app) for ten
     *  minutes (left on with a menu showing). A phone is always free: its rule is the battery. */
    static boolean tvFree(Context c) {
        if (hasBattery(c)) return true;
        if (!c.getSystemService(PowerManager.class).isInteractive()) return true;
        SharedPreferences p = prefs(c);
        long now = System.currentTimeMillis(), quiet = p.getLong("tvQuiet", 0);
        if (c.getSystemService(android.media.AudioManager.class).isMusicActive()) {
            if (quiet != 0) p.edit().putLong("tvQuiet", 0).apply();
            return false;
        }
        if (quiet == 0) { p.edit().putLong("tvQuiet", now).apply(); return false; }
        if (now - quiet < TV_QUIET) return false;
        Log.i(TAG, "[start] TV on but idle for " + (now - quiet) / 60000 + " min: converting");
        return true;
    }

    /** Starts the conversion now if it may run: the app is open, so Android lets it start. */
    static void startIfAllowed(Context c) {
        if (HelperService.running || !mayStart(c)) return;
        try {
            c.startForegroundService(new Intent(c, HelperService.class));
            Log.i(TAG, "[start] converting while the app is open");
        } catch (Exception notAllowed) {
            Log.i(TAG, "[start] Android held it back: " + notAllowed);
            prefs(c).edit().putLong("blocked", System.currentTimeMillis() / 1000).apply();
        }
    }

    /** The NAS's home address can change (a router handing out another): asked for again now and then. */
    private static void refreshHome(Context c) {
        SharedPreferences p = prefs(c);
        if (System.currentTimeMillis() - p.getLong("lanAt", 0) < DAY) return;
        try {
            JSONObject j = new JSONObject(VaultApi.get(server(c) + "api/helpers", 8000, 15000));
            p.edit().putString("lan", j.optString("lan")).putLong("lanAt", System.currentTimeMillis()).apply();
        } catch (Exception ignored) {
            // Kept as it was.
        }
    }

    /** Has Android run HelperJob every 15 minutes on an unmetered network; mayStart decides the rest. */
    static void schedule(Context c) {
        JobScheduler js = c.getSystemService(JobScheduler.class);
        if (js.getPendingJob(OLD_JOB) != null) js.cancel(OLD_JOB);
        if (js.getPendingJob(JOB) != null) return;
        // Every 15 minutes (Android's shortest) on an unmetered network; rule() decides the rest.
        JobInfo.Builder b = new JobInfo.Builder(JOB, new ComponentName(c, HelperJob.class))
                .setRequiredNetworkType(JobInfo.NETWORK_TYPE_UNMETERED)
                .setPeriodic(15 * 60 * 1000L)
                .setPersisted(true);
        // Never at Android's low battery.
        if (hasBattery(c)) b.setRequiresBatteryNotLow(true);
        js.schedule(b.build());
    }

    /** Android lets the conversion start in the background only for an app it doesn't hold back to save battery:
     *  asked for once, and again at most once a week while it isn't allowed. */
    static void askToRun(Activity a) {
        if (!joined(a)) return;
        PowerManager pm = a.getSystemService(PowerManager.class);
        if (pm.isIgnoringBatteryOptimizations(a.getPackageName())) return;
        SharedPreferences p = prefs(a);
        if (System.currentTimeMillis() - p.getLong("askedRun", 0) < 7 * DAY) return;
        p.edit().putLong("askedRun", System.currentTimeMillis()).apply();
        new android.app.AlertDialog.Builder(a)
                .setTitle("Helping V-alt")
                .setMessage((MainActivity.onTV(a) ? "In standby, this TV" : "On Wi-Fi at 75% battery or more, or while it charges, this phone")
                        + " converts films so they play on every TV. Never on mobile data.\n\nAllow V-alt to run in the background.")
                .setPositiveButton("OK", (d, w) -> {
                    try {
                        a.startActivity(new Intent(Settings.ACTION_REQUEST_IGNORE_BATTERY_OPTIMIZATIONS, Uri.parse("package:" + a.getPackageName())));
                    } catch (Exception ignored) {
                        // A phone without that screen: it runs when Android lets it.
                    }
                })
                .setCancelable(false)
                .show();
    }

    /** The battery level (%) below which the phone never converts: its person's choice, 30 to 50. */
    static int minBattery(Context c) { return Math.max(30, Math.min(50, prefs(c).getInt("battery", 30))); }

    static void setMinBattery(Context c, int pct) { prefs(c).edit().putInt("battery", Math.max(30, Math.min(50, pct))).apply(); }

    /** How fast this device is, as it measured itself: "down" and "up" in bytes a second (at home and away apart),
     *  "conv" in seconds of 1080p film converted a second. Until measured, cautious guesses. */
    static double speed(Context c, String what, boolean near) {
        String k = what.equals("conv") ? "conv" : what + (near ? "Near" : "Far");
        double guess;
        switch (k) {
            case "downNear": case "upNear": guess = 4e6; break; // a Pi on the home network
            case "downFar": guess = 1.5e6; break;
            case "upFar": guess = 0.5e6; break;                 // home broadband sends slowly
            default: guess = MainActivity.onTV(c) ? 0.3 : 0.8;  // a TV's processor is slow
        }
        return Double.longBitsToDouble(prefs(c).getLong("speed." + k, Double.doubleToLongBits(guess)));
    }

    /** Notes a measured speed, weighed with what was known (a single slow evening doesn't decide). */
    static void noteSpeed(Context c, String what, boolean near, double v) {
        if (!(v > 0) || Double.isInfinite(v)) return;
        String k = what.equals("conv") ? "conv" : what + (near ? "Near" : "Far");
        SharedPreferences p = prefs(c);
        double was = p.contains("speed." + k) ? speed(c, what, near) : v;
        p.edit().putLong("speed." + k, Double.doubleToLongBits(was * 0.5 + v * 0.5)).apply();
    }

    /** Whether the device runs on a battery (a TV doesn't). */
    static boolean hasBattery(Context c) {
        Intent b = c.registerReceiver(null, new android.content.IntentFilter(Intent.ACTION_BATTERY_CHANGED));
        return b != null && b.getBooleanExtra(android.os.BatteryManager.EXTRA_PRESENT, false) && !MainActivity.onTV(c);
    }

    /** The speed (Mbit/s) below which fetching or sending a film waits: its person's choice, 1 to 1.5. */
    static float slowMbps(Context c) { return Math.max(1f, Math.min(1.5f, prefs(c).getFloat("slow", 1f))); }

    static void setSlowMbps(Context c, float mbps) { prefs(c).edit().putFloat("slow", Math.max(1f, Math.min(1.5f, mbps))).apply(); }

    /** The same floor, in bytes a second. */
    static double slowFloor(Context c) { return slowMbps(c) * 1e6 / 8; }

    /** The battery's level now, in %. */
    static int battery(Context c) {
        return c.getSystemService(android.os.BatteryManager.class).getIntProperty(android.os.BatteryManager.BATTERY_PROPERTY_CAPACITY);
    }

    /** Whether the phone is on a network that costs nothing: never mobile data or a hotspot, even through Tailscale
     *  (Android counts a VPN as metered when what's under it is). */
    static boolean onFreeNetwork(Context c) {
        ConnectivityManager cm = c.getSystemService(ConnectivityManager.class);
        return cm.getActiveNetwork() != null && !cm.isActiveNetworkMetered();
    }

    /** The app's own id on this device (Android's, for this app: kept across reinstalls), so the NAS knows the same
     *  device joining again, whatever it's called. */
    static String installId(Context c) {
        try {
            String id = Settings.Secure.getString(c.getContentResolver(), Settings.Secure.ANDROID_ID);
            return id == null ? "" : id;
        } catch (Exception e) {
            return "";
        }
    }

    /** What the phone is called on a film's page: the name its owner gave it, else its model. */
    static String deviceName(Context c) {
        String n = null;
        try {
            n = Settings.Global.getString(c.getContentResolver(), Settings.Global.DEVICE_NAME);
        } catch (Exception ignored) { }
        if (n == null || n.trim().isEmpty()) n = Build.MODEL;
        n = n.trim();
        return n.length() > 60 ? n.substring(0, 60) : n;
    }

    /** Every 15 minutes on an unmetered network: the conversion starts if the rule says so (as a service of its own,
     *  since a film takes longer than Android gives a job). */
    public static class HelperJob extends JobService {
        @Override
        public boolean onStartJob(JobParameters params) {
            // A TV switched off: its quiet clock starts again next time it's on.
            if (!getSystemService(PowerManager.class).isInteractive()) Lending.prefs(this).edit().putLong("tvQuiet", 0).apply();
            if (Lending.joined(this) && !HelperService.running && Lending.mayStart(this)) {
                try {
                    startForegroundService(new Intent(this, HelperService.class));
                } catch (Exception notAllowed) {
                    // Android held it back (the app isn't allowed to start in the background): noted, and said to the
                    // NAS the next time it asks, so the device shows why it never converts.
                    Log.w(TAG, "[job] Android kept the conversion from starting: " + notAllowed);
                    Lending.prefs(this).edit().putLong("blocked", System.currentTimeMillis() / 1000).apply();
                }
            }
            return false;
        }

        @Override
        public boolean onStopJob(JobParameters params) { return false; }
    }

    /**
     * This device (a phone, an Android TV) converting films for the NAS (see Lending): it asks for a film, fetches it, makes its picture again as
     * H.264 that an older Chromecast plays (High 4.1, at most 1080p, 8-bit) with the VLC inside the app, and sends the
     * picture back in pieces; the NAS adds the film's own sound and subtitles. A film at a time, for as long as the phone
     * stays on a network that costs nothing: on mobile data it stops at once (what it fetched is kept for next time).
     *
     * It takes a film whenever it's on a free network at 75% or more, in use or not, or plugged in at or above the
     * battery level its person chose (30 to 50%), and only one the NAS reckons it can finish in half an hour, from the
     * speeds the device measured itself (fetching, converting, sending back). That film it finishes, whoever picks the
     * phone up or unplugs it; it waits only while it's warm (and a TV while someone's watching), and stops at Android's
     * low battery. A fetch or a send slower than its person's floor (1 to 1.5 Mbit/s) waits, and carries on once it's quicker again.
     *
     * At home it speaks to the NAS's helpers' port directly over the Wi-Fi; anywhere else, over the tailnet.
     */
    @OptIn(markerClass = UnstableApi.class) // Media3 Transformer is marked unstable; its version is pinned
    public static class HelperService extends Service {
        static volatile boolean running;

        private static final String CHANNEL = "helping", OLD_CHANNEL = "lending"; // "lending" was hidden (minimum)
        private static final int ID = 8;
        private static final int PIECE = 16 << 20;
        private static final float WARM = 41f, COOL = 38f; // the battery's °C: waits above WARM until it's back to COOL
        static final double BUDGET = 30 * 60; // seconds: the most a film may take, by the device's own speeds
        private static final long SLOW_WAIT = 60_000;

        private volatile boolean stop;
        // Handing a film back after a stop: the one message still sent (it used to be refused, so the NAS kept the film
        // as "converting" for 45 minutes).
        private volatile boolean leaving;
        // When the free network went (0: it's here): a blip is waited out for a minute before anything stops.
        private volatile long netGoneAt;
        private static final long NET_WAIT = 60_000;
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
        static final class Job {
            String path;
            long size, mtime;
            double seconds;
            int rate, height;
            boolean pieces;
        }

        @Override
        public IBinder onBind(Intent i) { return null; }

        @Override
        public void onCreate() {
            super.onCreate();
            NotificationManager nm = getSystemService(NotificationManager.class);
            nm.deleteNotificationChannel(OLD_CHANNEL);
            // Low: shown in the status bar and the shade with its progress bar, without a sound.
            NotificationChannel ch = new NotificationChannel(CHANNEL, "Converting for V-alt", NotificationManager.IMPORTANCE_LOW);
            ch.setShowBadge(false);
            ch.setSound(null, null);
            nm.createNotificationChannel(ch);
            wake = getSystemService(PowerManager.class).newWakeLock(PowerManager.PARTIAL_WAKE_LOCK, "valt:lend");
            wifi = ((WifiManager) getApplicationContext().getSystemService(WIFI_SERVICE)).createWifiLock(WifiManager.WIFI_MODE_FULL_HIGH_PERF, "valt:lend");
            // Unplugged with no film going: nothing more is started (a film going is finished).
            power = new BroadcastReceiver() {
                @Override public void onReceive(Context c, Intent i) { if (current == null && Lending.rule(c) != Go.START) halt(); }
            };
            registerReceiver(power, new IntentFilter(Intent.ACTION_POWER_DISCONNECTED));
            // Off a free network (Wi-Fi gone, mobile data taking over): nothing is sent over mobile data (connect refuses),
            // and the work waits a minute for the Wi-Fi to come back before it stops; a blip no longer ends a film.
            onNetwork = new ConnectivityManager.NetworkCallback() {
                @Override public void onLost(Network n) { netChanged(); }
                @Override public void onCapabilitiesChanged(Network n, NetworkCapabilities caps) { netChanged(); }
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
            try { if (screen != null) unregisterReceiver(screen); } catch (Exception ignored) { }
            try { getSystemService(ConnectivityManager.class).unregisterNetworkCallback(onNetwork); } catch (Exception ignored) { }
            super.onDestroy();
        }

        private static double pixels(Job j) { return j.height > 0 ? (double) j.height * j.height / (1080.0 * 1080.0) : 1; }

        private void netChanged() {
            if (Lending.onFreeNetwork(this)) {
                if (netGoneAt != 0) Log.i(TAG, "[work] Wi-Fi back after " + (System.currentTimeMillis() - netGoneAt) / 1000 + " s");
                netGoneAt = 0;
                return;
            }
            if (netGoneAt != 0) return;
            long gone = netGoneAt = System.currentTimeMillis();
            Log.i(TAG, "[work] off Wi-Fi: waiting up to a minute");
            new Thread(() -> {
                try { Thread.sleep(NET_WAIT); } catch (InterruptedException ignored) { }
                if (netGoneAt == gone && !Lending.onFreeNetwork(this)) { Log.i(TAG, "[work] no Wi-Fi for a minute: stopping"); halt(); }
            }, "valt-lend-net").start();
        }

        /** Waits for the free network to come back (at most a minute from when it went); false if it didn't. */
        private boolean waitNet(Route r, Job j, String stage, double done) throws InterruptedException {
            if (Lending.onFreeNetwork(this)) return true;
            note("Waiting · no Wi-Fi", done);
            while (!stop && !Lending.onFreeNetwork(this)) Thread.sleep(1000);
            return !stop;
        }

        private void halt() {
            stop = true;
            HttpURLConnection c = open;
            if (c != null) c.disconnect();
        }

        // When this run began, and when the TV's screen last came on: switched on during a run, someone's about to watch.
        private volatile long runStart, screenOnAt;
        private BroadcastReceiver screen;

        /** A TV someone's watching (or about to): something playing, or switched on since the run began. */
        private boolean tvBusy() {
            if (Lending.hasBattery(this) || !getSystemService(PowerManager.class).isInteractive()) return false;
            return screenOnAt > runStart || getSystemService(android.media.AudioManager.class).isMusicActive();
        }

        private void work() {
            runStart = System.currentTimeMillis();
            screen = new BroadcastReceiver() {
                @Override public void onReceive(Context c, Intent i) { screenOnAt = System.currentTimeMillis(); }
            };
            registerReceiver(screen, new IntentFilter(Intent.ACTION_SCREEN_ON));
            wake.acquire(12 * 3600 * 1000L);
            wifi.acquire();
            try {
                while (!stop && Lending.rule(this) == Go.START) {
                    if (!one()) break;
                }
            } catch (Exception e) {
                Log.w(TAG, "[work] stopped: " + e);
            } finally {
                if (wifi.isHeld()) wifi.release();
                if (wake.isHeld()) wake.release();
                running = false;
                stopForeground(STOP_FOREGROUND_REMOVE);
                stopSelf();
            }
        }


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
            if (j.pieces) return workInPieces(r, j);
            long started = System.currentTimeMillis();
            Log.i(TAG, "[work] took " + j.path + " (" + (j.size >> 20) + " MB, " + (r.tailnet ? "over Tailscale" : "at home") + ")");
            File dir = workDir();
            String name = sha(j.path + "|" + j.size + "|" + j.mtime);
            File src = new File(dir, name + ".src"), out = new File(dir, name + ".mp4");
            // Only this film's files are kept: anything of an earlier one goes.
            File[] old = dir.listFiles();
            if (old != null) for (File f : old) if (!f.getName().startsWith(name)) f.delete();
            long picture = (long) (j.rate / 8.0 * j.seconds * 1.2);
            long need = (j.size - (src.exists() ? src.length() : 0)) + picture + (200L << 20);
            if (new StatFs(dir.getPath()).getAvailableBytes() < need) {
                Log.w(TAG, "[work] not enough space: " + (need >> 20) + " MB needed");
                note("Not enough space", -1);
                return false;
            }
            if (!fetch(r, j, src)) return false;
            String why = convert(r, j, src, out);
            if (stop) return false;
            if (why != null) {
                Log.w(TAG, "[work] " + j.path + " couldn't be converted: " + why);
                failed(r, j, why);
                out.delete();
                src.delete();
                return true;
            }
            if (!send(r, j, out)) return false;
            src.delete();
            out.delete();
            Log.i(TAG, "[work] " + j.path + " done in " + (System.currentTimeMillis() - started) / 60000 + " min");
            return true;
        }

        /** Where a film and its picture are kept while it works on them. */
        private File workDir() {
            File dir = new File(getExternalCacheDir() != null ? getExternalCacheDir() : getCacheDir(), "lend");
            dir.mkdirs();
            return dir;
        }

        /** A film in pieces (PieceRun): a stop loses at most the piece it was on, the rest stay on the NAS. */
        private boolean workInPieces(Route r, Job j) throws Exception {
            long started = System.currentTimeMillis();
            Log.i(TAG, "[work] took " + j.path + " in pieces (" + (j.size >> 20) + " MB, " + (r.tailnet ? "over Tailscale" : "at home") + ")");
            File dir = workDir();
            File[] old = dir.listFiles();
            if (old != null) for (File f : old) f.delete();
            PieceRun.Nas nas = new PieceRun.Nas() {
                @Override public JSONObject pieces() throws Exception { return getJSON(r, "pieces?path=" + enc(j.path)); }
                @Override public boolean fetch(int i, File to) throws Exception { return fetchPiece(r, j, i, to); }
                @Override public String send(int i, File from) throws Exception { return sendPiece(r, j, i, from); }
                @Override public void sleep(long ms) throws InterruptedException { for (long w = 0; w < ms && !stop; w += 500) Thread.sleep(500); }
                @Override public boolean stopped() { return stop; }
            };
            PieceRun.Encoder enc = (pc, from, to) -> {
                Job pj = copy(j);
                pj.seconds = pc.end - pc.start;
                pieceBase = pc.base;
                pieceShare = pc.share;
                Log.i(TAG, "[convert] piece " + pc.i + " (" + Math.round(pc.start) + "-" + Math.round(pc.end) + " s)");
                return convert(r, pj, from, to);
            };
            try {
                String result = new PieceRun(nas, enc, dir, (line) -> Log.i(TAG, "[pieces] " + line)).run();
                if (result == null) {
                    Log.i(TAG, "[work] " + j.path + " done in " + (System.currentTimeMillis() - started) / 60000 + " min");
                    note("Sent", 1);
                    return true;
                }
                if (stop) return false;
                Log.w(TAG, "[work] " + j.path + ": " + result);
                if (result.startsWith("couldn't convert: ")) { failed(r, j, result.substring(18)); return true; }
                return false;
            } finally {
                pieceBase = pieceShare = 0;
            }
        }

        private static Job copy(Job j) {
            Job c = new Job();
            c.path = j.path; c.size = j.size; c.mtime = j.mtime; c.seconds = j.seconds; c.rate = j.rate; c.height = j.height;
            return c;
        }

        private JSONObject getJSON(Route r, String query) throws Exception {
            HttpURLConnection c = connect(r, q(r, query), 10000, 30000);
            try {
                if (c.getResponseCode() != 200) throw new IOException("the NAS said " + c.getResponseCode());
                try (InputStream in = c.getInputStream()) { return new JSONObject(new String(IO.readAll(in), StandardCharsets.UTF_8)); }
            } finally {
                c.disconnect();
            }
        }

        /** One piece as cut, into to, carrying on from what's there; waits out Wi-Fi blips. */
        private boolean fetchPiece(Route r, Job j, int i, File to) throws Exception {
            for (int tries = 0; tries < 5 && !stop; tries++) {
                long have = to.exists() ? to.length() : 0;
                try {
                    HttpURLConnection c = connect(r, q(r, "piece?path=" + enc(j.path) + "&i=" + i), 10000, 60000);
                    try {
                        if (have > 0) c.setRequestProperty("Range", "bytes=" + have + "-");
                        int code = c.getResponseCode();
                        if (code == 416) return true; // all of it was here
                        if (code == 200) have = 0;
                        else if (code != 206) return false;
                        long t0 = System.currentTimeMillis(), b0 = have;
                        try (InputStream in = c.getInputStream(); OutputStream o = new FileOutputStream(to, have > 0)) {
                            byte[] buf = new byte[256 * 1024];
                            int n;
                            while ((n = in.read(buf)) > 0) {
                                if (stop) return false;
                                o.write(buf, 0, n);
                                have += n;
                            }
                        }
                        measure("down", !r.tailnet, have - b0, t0);
                        return true;
                    } finally {
                        c.disconnect();
                    }
                } catch (IOException dropped) {
                    if (stop) return false;
                    if (!Lending.onFreeNetwork(this)) { tries--; if (!waitNet(r, j, "downloading", -1)) return false; continue; }
                    Thread.sleep(5000);
                }
            }
            return false;
        }

        /** One converted piece, sent in parts: null once the NAS has it, "done" once that finished the film, else why not. */
        private String sendPiece(Route r, Job j, int i, File from) throws Exception {
            long size = from.length(), at = 0;
            for (int tries = 0; tries < 8 && !stop; ) {
                int len = (int) Math.min(PIECE, size - at);
                try {
                    long t0 = System.currentTimeMillis();
                    HttpURLConnection c = connect(r, q(r, "picture?path=" + enc(j.path) + "&piece=" + i + "&at=" + at + "&size=" + size), 10000, 300000);
                    try {
                        c.setRequestMethod("PUT");
                        c.setDoOutput(true);
                        c.setFixedLengthStreamingMode(len);
                        try (FileInputStream in = new FileInputStream(from); OutputStream o = c.getOutputStream()) {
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
                        if (code == 200 || code == 409) {
                            long had = at;
                            at = o.optLong("have", at);
                            if (at - had >= (4 << 20)) measure("up", !r.tailnet, at - had, t0);
                            if (code == 200 && at >= size) return o.optBoolean("done") ? "done" : null;
                            continue;
                        }
                        if (code == 422) return "couldn't convert: " + o.optString("error", "the NAS refused the piece");
                        tries++;
                    } finally {
                        c.disconnect();
                    }
                } catch (IOException dropped) {
                    if (stop) return "stopped";
                    if (!Lending.onFreeNetwork(this)) { if (!waitNet(r, j, "uploading", -1)) return "stopped"; continue; }
                    tries++;
                    Thread.sleep(5000);
                }
            }
            return "couldn't send it";
        }

        // --- the NAS ---

        /** At home (its helpers' port answers over the Wi-Fi) or anywhere else (the tailnet). */
        private Route route() {
            String lan = Lending.prefs(this).getString("lan", "");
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
            return new Route(Lending.server(this) + "api/helper/", null, true);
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
            if ((stop && !leaving) || !Lending.onFreeNetwork(this)) throw new IOException("stopped");
            URL u = new URL(r.base + path);
            HttpURLConnection c = (HttpURLConnection) (r.net != null ? r.net.openConnection(u) : u.openConnection());
            c.setConnectTimeout(connectMs);
            c.setReadTimeout(readMs);
            c.setRequestProperty("Authorization", "Bearer " + Lending.key(this));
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
            // Unplugged, only a film it can finish in half an hour, by its own measured speeds, here; plugged in, any.
            boolean near = !r.tailnet;
            boolean unplugged = Lending.hasBattery(this) && !Lending.charging(this);
            String ask = "next?room=" + room + (r.tailnet ? "&near=0" : "") + "&budget=" + (unplugged ? (int) BUDGET : 0)
                    + "&down=" + (long) Lending.speed(this, "down", near) + "&up=" + (long) Lending.speed(this, "up", near)
                    + "&conv=" + Lending.speed(this, "conv", near) + "&ten=" + (tenBit() ? 1 : 0)
                    + "&blocked=" + Lending.prefs(this).getLong("blocked", 0) + "&pieces=1";
            HttpURLConnection c = connect(r, ask, 8000, 60000);
            try {
                int code = c.getResponseCode();
                if (code == 403) {
                    // The NAS doesn't know this phone any more (taken back): it joins again next time the app opens.
                    Lending.prefs(this).edit().remove("key").apply();
                    return null;
                }
                if (code == 204) Log.i(TAG, "[work] nothing for this device: " + c.getHeaderField("X-Why"));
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
                j.pieces = o.optBoolean("pieces");
                return j.seconds > 0 ? j : null;
            } finally {
                c.disconnect();
            }
        }

        // While converting in pieces: where this piece starts in the whole film, and its share of it (0: not in pieces).
        private volatile double pieceBase, pieceShare;

        private void report(Route r, Job j, String stage, double done, String paused) {
            if (pieceShare > 0 && done < 1) done = pieceBase + done * pieceShare;
            // The rule says stop (unplugged at 15%): whatever's going stops. Off Wi-Fi is waited out a minute (netChanged).
            if (Lending.rule(this) == Go.STOP && Lending.onFreeNetwork(this)) halt();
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
            leaving = true;
            try {
                post(r, "release", new JSONObject().put("path", j.path));
                Log.i(TAG, "[work] handed " + j.path + " back to the NAS");
            } catch (Exception e) {
                // Not reachable (no Wi-Fi): the NAS lets it go by itself after a while.
                Log.w(TAG, "[work] couldn't hand it back: " + e);
            } finally {
                leaving = false;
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
            if (bytes >= (8 << 20) && secs > 2) Lending.noteSpeed(this, what, near, bytes / secs);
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
                                    if (windowBytes / ((t - windowAt) / 1000.0) < Lending.slowFloor(this)) throw new Slow();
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
                    if (!Lending.onFreeNetwork(this)) { tries--; if (!waitNet(r, j, "downloading", (double) src.length() / j.size)) return false; continue; }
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
            Log.w(TAG, "[convert] the video chip couldn't convert it (" + why + "); trying VLC");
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
                                    Log.w(TAG, "[convert] video chip", e);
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
                    Log.w(TAG, "[convert] video chip", e);
                    ended.countDown();
                }
            });
            long active = 0;
            ProgressHolder ph = new ProgressHolder();
            try {
                while (!ended.await(2, TimeUnit.SECONDS)) {
                    if (stop) return null;
                    active += 2000;
                    // A TV gives its chip back as soon as someone watches: the film goes back to the NAS, with every
                    // piece already sent kept.
                    if (tvBusy()) {
                        Log.i(TAG, "[convert] someone's watching the TV: stopping");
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
            if (active >= 20000) Lending.noteSpeed(this, "conv", !r.tailnet, j.seconds * pixels(j) / (active / 1000.0));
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
            if (active >= 20000) Lending.noteSpeed(this, "conv", !r.tailnet, j.seconds * pixels(j) / (active / 1000.0));
            return null;
        }

        private boolean warm;

        /** Why the conversion waits now: someone's using the phone, or it's warm; null to go on. */
        private String waitWhy() {
            // A film it started goes on to the end, whoever picks the phone up; a TV waits while someone's watching, as
            // converting would make what they watch stutter.
            boolean tv = !Lending.hasBattery(this);
            if (tv) return tvBusy() ? "TV on" : null;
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
                            if (at - had >= (4 << 20) && (at - had) / secs < Lending.slowFloor(this)) waitSlow(r, j, "uploading", done);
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
                    if (!Lending.onFreeNetwork(this)) { if (!waitNet(r, j, "uploading", (double) at / size)) return false; continue; }
                    tries++;
                    Thread.sleep(5000);
                }
            }
            return false;
        }

        // --- the notification Android asks for ---

        private Notification note(String what, double done) {
            long now = System.currentTimeMillis();
            Job j = current;
            String film = null;
            if (j != null && j.path != null) {
                film = j.path.substring(j.path.lastIndexOf('/') + 1);
                int dot = film.lastIndexOf('.');
                if (dot > 0) film = film.substring(0, dot);
                film = film.replace('.', ' ');
            }
            if (pieceShare > 0 && done >= 0 && done < 1) done = pieceBase + done * pieceShare;
            Notification.Builder b = new Notification.Builder(this, CHANNEL)
                    .setSmallIcon(R.drawable.ic_bell)
                    .setContentTitle(film == null ? "Converting for your NAS" : film)
                    .setContentText(done >= 0 ? what + " · " + (int) (done * 100) + "%" : what)
                    .setOngoing(true)
                    .setOnlyAlertOnce(true)
                    .setContentIntent(PendingIntent.getActivity(this, 0, new Intent(this, MainActivity.class), PendingIntent.FLAG_IMMUTABLE));
            b.setProgress(100, done < 0 ? 0 : (int) (done * 100), done < 0);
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

    /** Converting a film a piece at a time: what's left is asked of the NAS (which keeps the pieces back, so it is the
     * checkpoint), each piece is fetched, converted and sent before the next. Plain Java, so it's tested on the JVM with
     * a fake NAS and encoder. run() says null when the film is done, else why it stopped. */
    static final class PieceRun {
        interface Nas {
            JSONObject pieces() throws Exception;          // {"pieces":[{i,start,end}], "have":[i], "cut":bool}
            boolean fetch(int i, File to) throws Exception; // the piece as cut
            String send(int i, File from) throws Exception; // null: kept; "done": that finished the film; else why not
            void sleep(long ms) throws InterruptedException;
            boolean stopped();
        }

        interface Encoder {
            /** The piece's picture as H.264 into to: null when made, else why not. */
            String convert(Piece pc, File from, File to) throws Exception;
        }

        static final class Piece {
            int i;
            double start, end, base, share; // base, share: where it starts in the film and how much of it, 0 to 1
        }

        interface Log { void line(String s); }

        private final Nas nas;
        private final Encoder enc;
        private final File dir;
        private final Log log;

        PieceRun(Nas nas, Encoder enc, File dir, Log log) { this.nas = nas; this.enc = enc; this.dir = dir; this.log = log; }

        String run() throws Exception {
            int waits = 0;
            while (!nas.stopped()) {
                JSONObject o = nas.pieces();
                org.json.JSONArray list = o.optJSONArray("pieces"), have = o.optJSONArray("have");
                java.util.HashSet<Integer> back = new java.util.HashSet<>();
                for (int k = 0; have != null && k < have.length(); k++) back.add(have.getInt(k));
                double total = 0;
                for (int k = 0; list != null && k < list.length(); k++) total = Math.max(total, list.getJSONObject(k).getDouble("end"));
                Piece next = null;
                for (int k = 0; list != null && k < list.length() && next == null; k++) {
                    JSONObject p = list.getJSONObject(k);
                    if (back.contains(p.getInt("i"))) continue;
                    next = new Piece();
                    next.i = p.getInt("i");
                    next.start = p.getDouble("start");
                    next.end = p.getDouble("end");
                }
                if (next == null) {
                    // All cut and back: the NAS finishes it. Not all cut yet: wait for the cutting (at most 30 min).
                    if (o.optBoolean("cut") && list != null && list.length() > 0) return null;
                    if (++waits > 360) return "the NAS didn't cut the film";
                    nas.sleep(5000);
                    continue;
                }
                waits = 0;
                // Where it is in the whole film, for the progress bar (the film's length is known once all are cut).
                double len = o.optBoolean("cut") ? total : Math.max(total, next.end);
                next.base = len > 0 ? next.start / len : 0;
                next.share = len > 0 ? (next.end - next.start) / len : 0;
                File from = new File(dir, "piece-" + next.i + ".mkv"), to = new File(dir, "piece-" + next.i + ".mp4");
                try {
                    log.line("piece " + next.i + ": fetching (" + back.size() + " of " + (list == null ? 0 : list.length()) + " back)");
                    if (!nas.fetch(next.i, from)) return nas.stopped() ? "stopped" : "couldn't fetch piece " + next.i;
                    String why = enc.convert(next, from, to);
                    if (nas.stopped()) return "stopped";
                    if (why != null) return "couldn't convert: " + why;
                    String sent = nas.send(next.i, to);
                    if ("done".equals(sent)) { log.line("piece " + next.i + " sent: the film is done"); return null; }
                    if (sent != null) return sent;
                    log.line("piece " + next.i + " sent");
                } finally {
                    from.delete();
                    to.delete();
                }
            }
            return "stopped";
        }
    }
}
