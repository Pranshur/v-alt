package io.github.pranshur.valt;

import android.Manifest;
import android.app.Notification;
import android.app.NotificationChannel;
import android.app.NotificationManager;
import android.app.PendingIntent;
import android.app.job.JobInfo;
import android.app.job.JobParameters;
import android.app.job.JobScheduler;
import android.app.job.JobService;
import android.content.ComponentName;
import android.content.Context;
import android.content.Intent;
import android.content.SharedPreferences;
import android.content.pm.PackageManager;
import android.net.Uri;

import org.json.JSONArray;
import org.json.JSONObject;


/**
 * V-alt's notifications, as Android ones: the web app's push doesn't reach inside the app, so the app asks V-alt
 * for anything new every quarter of an hour (as often as Android lets an app look in the background) and whenever
 * it's opened, and shows what's new: a download finished, the drive needs a look.
 */
public class NoticeJob extends JobService {
    private static final int JOB = 11;
    private static final String CHANNEL = "notices", CHANNEL_ALERTS = "alerts";

    static boolean enabled(Context c) {
        return c.getSharedPreferences("valt", MODE_PRIVATE).getBoolean("notices", false)
                && c.checkSelfPermission(Manifest.permission.POST_NOTIFICATIONS) == PackageManager.PERMISSION_GRANTED;
    }

    /** Turns them on or off; on, it starts from what's there now rather than everything ever said. */
    static void set(Context c, boolean on) {
        SharedPreferences p = c.getSharedPreferences("valt", MODE_PRIVATE);
        p.edit().putBoolean("notices", on).apply();
        JobScheduler js = c.getSystemService(JobScheduler.class);
        if (!on) { js.cancel(JOB); return; }
        if (p.getLong("noticeSeen", 0) == 0) p.edit().putLong("noticeSeen", System.currentTimeMillis() / 1000).apply();
        js.schedule(new JobInfo.Builder(JOB, new ComponentName(c, NoticeJob.class))
                .setRequiredNetworkType(JobInfo.NETWORK_TYPE_ANY)
                .setPeriodic(15 * 60 * 1000L)
                .setPersisted(true)
                .build());
    }

    @Override
    public boolean onStartJob(JobParameters params) {
        new Thread(() -> {
            check(this);
            Downloads.sync(this);
            jobFinished(params, false);
        }).start();
        return true;
    }

    @Override
    public boolean onStopJob(JobParameters params) { return true; }

    /** Asks V-alt for anything new and shows it. */
    static void check(Context c) {
        if (!enabled(c)) return;
        SharedPreferences p = c.getSharedPreferences("valt", MODE_PRIVATE);
        String base = p.getString("server", BuildConfig.VAULT_URL);
        if (base == null || base.isEmpty()) return;
        try {
            String body = VaultApi.get(base + "api/notifications", 8000, 15000);
            JSONArray items = new JSONObject(body).optJSONArray("items");
            if (items == null) return;
            long seen = p.getLong("noticeSeen", 0), newest = seen;
            NotificationManager nm = c.getSystemService(NotificationManager.class);
            channels(nm);
            // Oldest of the new first, so they stack in order.
            for (int i = items.length() - 1; i >= 0; i--) {
                JSONObject n = items.getJSONObject(i);
                long t = n.optLong("time");
                if (t <= seen) continue;
                newest = Math.max(newest, t);
                String link = n.optString("link", "");
                Intent open = new Intent(c, MainActivity.class).setAction(Intent.ACTION_VIEW)
                        .setData(Uri.parse(link.isEmpty() ? base : base + link.replaceFirst("^/", "")));
                boolean alert = "alert".equals(n.optString("kind"));
                Notification.Builder b = new Notification.Builder(c, alert ? CHANNEL_ALERTS : CHANNEL)
                        .setSmallIcon(R.drawable.ic_bell)
                        .setContentTitle(n.optString("title"))
                        .setContentText(n.optString("body"))
                        .setStyle(new Notification.BigTextStyle().bigText(n.optString("body")))
                        .setAutoCancel(true)
                        .setWhen(t * 1000)
                        .setShowWhen(true)
                        .setContentIntent(PendingIntent.getActivity(c, n.optString("id").hashCode(), open, PendingIntent.FLAG_IMMUTABLE));
                nm.notify(n.optString("id").hashCode(), b.build());
            }
            p.edit().putLong("noticeSeen", newest).apply();
        } catch (Exception ignored) {
            // Not reachable now (Tailscale off): asked again next time.
        }
    }

    private static void channels(NotificationManager nm) {
        nm.createNotificationChannel(new NotificationChannel(CHANNEL, "Updates", NotificationManager.IMPORTANCE_DEFAULT));
        nm.createNotificationChannel(new NotificationChannel(CHANNEL_ALERTS, "NAS alerts", NotificationManager.IMPORTANCE_HIGH));
    }
}
