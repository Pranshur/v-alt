package io.github.pranshur.valt;

import android.app.Notification;
import android.app.NotificationChannel;
import android.app.NotificationManager;
import android.app.PendingIntent;
import android.app.Service;
import android.content.Intent;
import android.content.pm.ServiceInfo;
import android.net.ConnectivityManager;
import android.net.Network;
import android.net.wifi.WifiManager;
import android.os.Build;
import android.os.IBinder;
import android.os.PowerManager;

import org.json.JSONObject;

import java.io.File;
import java.io.FileOutputStream;
import java.io.IOException;
import java.io.InputStream;
import java.io.OutputStream;
import java.net.HttpURLConnection;

/**
 * Downloads films and episodes one at a time, carrying on with the app closed and picking up where it stopped when
 * the connection comes back. Its progress shows in the app's Downloads; Android asks for a notification while it
 * works in the background, kept to one quiet line.
 */
public class DownloadService extends Service {
    private static final String CHANNEL = "downloads";
    private static final int ID = 7;
    private static volatile String cancelled = null;
    private static volatile String working = null;

    private Thread worker;
    private PowerManager.WakeLock wake;
    private WifiManager.WifiLock wifi;
    private ConnectivityManager.NetworkCallback onNetwork;

    /** Stops the download with this id if it's the one going. */
    static void cancel(String id) {
        if (id != null && id.equals(working)) cancelled = id;
    }

    @Override
    public IBinder onBind(Intent i) { return null; }

    @Override
    public void onCreate() {
        super.onCreate();
        NotificationManager nm = getSystemService(NotificationManager.class);
        NotificationChannel ch = new NotificationChannel(CHANNEL, "Downloads", NotificationManager.IMPORTANCE_LOW);
        ch.setShowBadge(false);
        ch.setSound(null, null);
        nm.createNotificationChannel(ch);
        wake = ((PowerManager) getSystemService(POWER_SERVICE)).newWakeLock(PowerManager.PARTIAL_WAKE_LOCK, "valt:download");
        wifi = ((WifiManager) getApplicationContext().getSystemService(WIFI_SERVICE)).createWifiLock(WifiManager.WIFI_MODE_FULL_HIGH_PERF, "valt:download");
        // A download waiting for a connection starts again the moment there's one.
        onNetwork = new ConnectivityManager.NetworkCallback() {
            @Override public void onAvailable(Network n) { kick(); }
        };
        ((ConnectivityManager) getSystemService(CONNECTIVITY_SERVICE)).registerDefaultNetworkCallback(onNetwork);
    }

    @Override
    public int onStartCommand(Intent intent, int flags, int startId) {
        Notification n = note("Getting ready…", 0, true);
        if (Build.VERSION.SDK_INT >= 29) startForeground(ID, n, ServiceInfo.FOREGROUND_SERVICE_TYPE_DATA_SYNC);
        else startForeground(ID, n);
        kick();
        return START_STICKY;
    }

    private synchronized void kick() {
        if (worker != null && worker.isAlive()) return;
        worker = new Thread(this::work, "valt-downloads");
        worker.start();
    }

    private void work() {
        wake.acquire(6 * 60 * 60 * 1000L);
        wifi.acquire();
        boolean waiting = false;
        try {
            JSONObject o;
            int failures = 0;
            while ((o = Downloads.next(this)) != null) {
                String id = o.optString("id");
                try {
                    fetch(o);
                    failures = 0;
                } catch (Cancelled c) {
                    // Paused or removed: the record says which already.
                } catch (IOException e) {
                    // No connection (Tailscale off, out of range): waits for one, then carries on.
                    if (!online()) {
                        Downloads.set(this, id, "state", "waiting");
                        waiting = true;
                        break;
                    }
                    if (++failures >= 3) {
                        JSONObject ch = new JSONObject();
                        try { ch.put("state", "failed"); ch.put("error", "Couldn't download it. Try again in a while."); } catch (Exception ignored) { }
                        Downloads.update(this, id, ch);
                        failures = 0;
                    } else {
                        try { Thread.sleep(3000L * failures); } catch (InterruptedException ie) { break; }
                    }
                }
            }
        } finally {
            working = null;
            if (wifi.isHeld()) wifi.release();
            if (wake.isHeld()) wake.release();
            if (waiting) {
                // Kept going, quietly, so it carries on by itself once there's a connection.
                getSystemService(NotificationManager.class).notify(ID, note("Waiting for a connection to your V-alt", 0, false));
            } else {
                stopForeground(STOP_FOREGROUND_REMOVE);
                stopSelf();
            }
        }
    }

    private static final class Cancelled extends Exception { }

    private boolean online() {
        ConnectivityManager cm = (ConnectivityManager) getSystemService(CONNECTIVITY_SERVICE);
        return cm.getActiveNetwork() != null;
    }

    // The film itself, picking up after the bytes already here; then its subtitles and poster, which are small.
    private void fetch(JSONObject o) throws IOException, Cancelled {
        String id = o.optString("id");
        working = id;
        cancelled = null;
        File file = new File(o.optString("file"));
        long have = file.exists() ? file.length() : 0;
        // The poster first (it's small), so Downloads shows what's coming while the film itself is on its way.
        if (o.optString("posterFile", "").isEmpty()) {
            String poster = small(o.optString("posterUrl"), new File(file.getPath() + ".jpg"));
            if (poster != null) Downloads.set(this, id, "posterFile", poster);
        }
        Downloads.set(this, id, "state", "downloading");
        HttpURLConnection h = VaultApi.open(o.optString("url"), 15000, 30000);
        if (have > 0) h.setRequestProperty("Range", "bytes=" + have + "-");
        int code = h.getResponseCode();
        if (code == 416) { // all here already
            h.disconnect();
        } else {
            if (code != 200 && code != 206) { h.disconnect(); throw new IOException("HTTP " + code); }
            if (code == 200) have = 0; // the NAS sent it whole: start again
            long total = have + Math.max(0, h.getContentLengthLong());
            Downloads.set(this, id, "total", total);
            String title = o.optString("title");
            try (InputStream in = h.getInputStream(); OutputStream out = new FileOutputStream(file, have > 0)) {
                byte[] buf = new byte[256 * 1024];
                long done = have, told = 0;
                int n;
                while ((n = in.read(buf)) > 0) {
                    if (id.equals(cancelled)) throw new Cancelled();
                    out.write(buf, 0, n);
                    done += n;
                    long now = System.currentTimeMillis();
                    if (now - told > 700) {
                        told = now;
                        Downloads.set(this, id, "done", done);
                        int pct = total > 0 ? (int) (done * 100 / total) : 0;
                        getSystemService(NotificationManager.class).notify(ID, note(title + " · " + pct + "%", pct, total <= 0));
                    }
                }
                Downloads.set(this, id, "done", done);
            } finally {
                h.disconnect();
            }
        }
        // Its scrubbing frames, if V-alt has made them (asked for now if not, and picked up when it's done).
        if (Downloads.get(this, id) != null && Downloads.get(this, id).optString("trickDir", "").isEmpty()) {
            String tp = trick(o.optString("path"), new File(file.getPath() + ".tp"));
            if (tp != null) Downloads.set(this, id, "trickDir", tp);
        }
        JSONObject ch = new JSONObject();
        try {
            String sub = small(o.optString("subtitleUrl"), new File(file.getPath() + subExt(o.optString("subtitleUrl"))));
            if (sub != null) ch.put("subtitleFile", sub);
            // Had at the start; tried once more if it couldn't be then.
            if (Downloads.get(this, id) != null && Downloads.get(this, id).optString("posterFile", "").isEmpty()) {
                String poster = small(o.optString("posterUrl"), new File(file.getPath() + ".jpg"));
                if (poster != null) ch.put("posterFile", poster);
            }
            ch.put("state", "done");
            ch.put("done", file.length());
            ch.put("total", file.length());
        } catch (Exception ignored) {
        }
        Downloads.update(this, id, ch);
    }

    // A film's scrubbing frames from V-alt, beside it: its sheets and how they're laid out.
    private String trick(String path, File dir) {
        try {
            //noinspection ResultOfMethodCallIgnored
            dir.mkdirs();
            String home = getSharedPreferences("valt", MODE_PRIVATE).getString("server", BuildConfig.VAULT_URL);
            String q = java.net.URLEncoder.encode(path, "UTF-8");
            File meta = new File(dir, "meta.json");
            if (small(home + "api/media/trickplay?path=" + q, meta) == null) return null;
            org.json.JSONObject o = new org.json.JSONObject(new String(java.nio.file.Files.readAllBytes(meta.toPath()), java.nio.charset.StandardCharsets.UTF_8));
            if (!o.optBoolean("ready")) { //noinspection ResultOfMethodCallIgnored
                meta.delete(); return null; }
            org.json.JSONObject m = o.getJSONObject("meta");
            try (java.io.OutputStream out = new FileOutputStream(meta)) { out.write(m.toString().getBytes(java.nio.charset.StandardCharsets.UTF_8)); }
            for (int k = 1; k <= m.getInt("sheets"); k++) {
                if (small(home + "api/media/trickplay/sheet?n=" + k + "&path=" + q, new File(dir, "s" + k + ".jpg")) == null) return null;
            }
            return dir.getPath();
        } catch (Exception e) {
            return null;
        }
    }

    // The subtitle file's own kind (.srt, .ass, .vtt), from its name in the link.
    private static String subExt(String url) {
        String u = android.net.Uri.decode(url == null ? "" : url).toLowerCase();
        for (String e : new String[]{".ass", ".ssa", ".vtt", ".sub"}) if (u.contains(e)) return e;
        return ".srt";
    }

    // A small file beside the film (subtitles, the poster): fine to go without if it can't be had.
    private String small(String url, File to) {
        if (url == null || url.isEmpty()) return null;
        try (OutputStream out = new FileOutputStream(to)) {
            out.write(VaultApi.getBytes(url, 10000, 20000));
            return to.getPath();
        } catch (Exception e) {
            return null;
        }
    }

    private Notification note(String text, int pct, boolean unknown) {
        PendingIntent open = PendingIntent.getActivity(this, 0, new Intent(this, DownloadsActivity.class), PendingIntent.FLAG_IMMUTABLE);
        return new Notification.Builder(this, CHANNEL)
                .setSmallIcon(R.drawable.ic_download)
                .setContentTitle("Downloading")
                .setContentText(text)
                .setProgress(100, pct, unknown)
                .setOngoing(true)
                .setOnlyAlertOnce(true)
                .setContentIntent(open)
                .build();
    }

    @Override
    public void onDestroy() {
        try { ((ConnectivityManager) getSystemService(CONNECTIVITY_SERVICE)).unregisterNetworkCallback(onNetwork); } catch (Exception ignored) { }
        super.onDestroy();
    }
}
