package io.github.pranshur.valt;

import android.app.Activity;
import android.app.PendingIntent;
import android.content.BroadcastReceiver;
import android.content.Context;
import android.content.Intent;
import android.content.pm.PackageInstaller;
import android.net.Uri;
import android.os.Build;
import android.provider.Settings;
import android.widget.Toast;

import java.io.File;
import java.io.FileInputStream;
import java.io.FileOutputStream;
import java.io.InputStream;
import java.io.OutputStream;
import java.net.HttpURLConnection;

/**
 * Updates the app from the NAS, inside the app: the new version is downloaded, then handed to Android's installer.
 * Android asks once for V-alt to be allowed to install apps, and confirms the first update; from then on (Android 12
 * and newer) V-alt updates itself with no questions, as it's the one that installed itself.
 */
final class Updater {
    /** How it's going, for the page: "downloading" with a percentage, "allow", "installing" or "failed". */
    interface Progress { void said(String state, int pct); }

    private static volatile boolean busy;
    // An install handed to Android and not yet answered: never a second one meanwhile (each would ask again).
    private static volatile boolean installing;
    // Sent to Settings to allow installing apps: tried once more on coming back, and only then.
    private static volatile boolean needsAllow;

    private Updater() { }

    static File file(Context c) { return new File(c.getCacheDir(), "update.apk"); }

    /** Downloads the new version and installs it. */
    static void start(Activity a, String url, Progress p) {
        if (busy) return;
        busy = true;
        new Thread(() -> {
            try {
                download(url, file(a), p);
                a.runOnUiThread(() -> install(a, p));
            } catch (Exception e) {
                p.said("failed", 0);
            } finally {
                busy = false;
            }
        }, "valt-update").start();
    }

    private static void download(String url, File to, Progress p) throws Exception {
        HttpURLConnection h = VaultApi.open(url, 15000, 30000);
        try (OutputStream out = new FileOutputStream(to)) {
            if (h.getResponseCode() != 200) throw new Exception("HTTP " + h.getResponseCode());
            long total = h.getContentLengthLong(), got = 0, told = 0;
            InputStream in = h.getInputStream();
            byte[] buf = new byte[128 * 1024];
            int n;
            while ((n = in.read(buf)) > 0) {
                out.write(buf, 0, n);
                got += n;
                long now = System.currentTimeMillis();
                if (now - told > 250) {
                    told = now;
                    p.said("downloading", total > 0 ? (int) (got * 100 / total) : 0);
                }
            }
        } finally {
            h.disconnect();
        }
        p.said("downloading", 100);
    }

    /** Installs what's been downloaded; first, if needed, asks for V-alt to be allowed to install apps. */
    static void install(Activity a, Progress p) {
        File f = file(a);
        if (!f.exists()) { p.said("failed", 0); return; }
        if (installing) return;
        if (!a.getPackageManager().canRequestPackageInstalls()) {
            needsAllow = true;
            p.said("allow", 0);
            a.startActivity(new Intent(Settings.ACTION_MANAGE_UNKNOWN_APP_SOURCES, Uri.parse("package:" + a.getPackageName())));
            return; // MainActivity tries again when it's back in front
        }
        p.said("installing", 100);
        installing = true;
        try {
            PackageInstaller pi = a.getPackageManager().getPackageInstaller();
            PackageInstaller.SessionParams params = new PackageInstaller.SessionParams(PackageInstaller.SessionParams.MODE_FULL_INSTALL);
            params.setAppPackageName(a.getPackageName());
            if (Build.VERSION.SDK_INT >= 31) params.setRequireUserAction(PackageInstaller.SessionParams.USER_ACTION_NOT_REQUIRED);
            int id = pi.createSession(params);
            try (PackageInstaller.Session s = pi.openSession(id)) {
                try (InputStream in = new FileInputStream(f); OutputStream out = s.openWrite("valt.apk", 0, f.length())) {
                    IO.copy(in, out);
                    s.fsync(out);
                }
                Intent done = new Intent(a, Done.class).setPackage(a.getPackageName());
                PendingIntent pending = PendingIntent.getBroadcast(a, id, done, PendingIntent.FLAG_UPDATE_CURRENT | PendingIntent.FLAG_MUTABLE);
                s.commit(pending.getIntentSender());
            }
        } catch (Exception e) {
            installing = false;
            p.said("failed", 0);
        }
    }

    /** Whether an update is waiting on permission to install apps, just granted: coming back from Settings carries on. */
    static boolean resumeAfterAllow(Context c) {
        if (!needsAllow || busy || installing || !file(c).exists() || !c.getPackageManager().canRequestPackageInstalls()) return false;
        needsAllow = false;
        return true;
    }

    /** Android's answer: it may want the first update confirmed; otherwise it's done (and the app restarts). */
    public static class Done extends BroadcastReceiver {
        @Override
        public void onReceive(Context c, Intent i) {
            int status = i.getIntExtra(PackageInstaller.EXTRA_STATUS, PackageInstaller.STATUS_FAILURE);
            if (status != PackageInstaller.STATUS_PENDING_USER_ACTION) installing = false;
            if (status == PackageInstaller.STATUS_PENDING_USER_ACTION) {
                Intent confirm = i.getParcelableExtra(Intent.EXTRA_INTENT);
                if (confirm != null) c.startActivity(confirm.addFlags(Intent.FLAG_ACTIVITY_NEW_TASK));
            } else if (status == PackageInstaller.STATUS_SUCCESS) {
                //noinspection ResultOfMethodCallIgnored
                file(c).delete();
            } else if (status != PackageInstaller.STATUS_FAILURE_ABORTED) {
                Toast.makeText(c, "The update couldn't be installed.", Toast.LENGTH_LONG).show();
            }
        }
    }
}
