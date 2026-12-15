package io.github.pranshur.valt;

import android.app.Activity;
import android.app.job.JobInfo;
import android.app.job.JobScheduler;
import android.content.ComponentName;
import android.content.Context;
import android.content.Intent;
import android.content.SharedPreferences;
import android.net.ConnectivityManager;
import android.net.Uri;
import android.os.Build;
import android.os.PowerManager;
import android.provider.Settings;

import org.json.JSONObject;

/**
 * This device, lent to the NAS: everyone with the film and series library lends their phones and Android TVs, which
 * convert films an older Chromecast can't play while they're plugged in, idle (a TV in standby), on a network that
 * costs nothing (never mobile data). The NAS gives a device a key when it joins; the conversion itself is
 * HelperService's, started by HelperJob when Android says the device is charging, idle and on an unmetered network.
 */
final class Lender {
    private Lender() { }

    private static final int JOB = 12;
    private static final long DAY = 24 * 3600 * 1000L;

    static SharedPreferences prefs(Context c) { return c.getSharedPreferences("lender", Context.MODE_PRIVATE); }

    static String key(Context c) { return prefs(c).getString("key", ""); }

    static boolean joined(Context c) { return !key(c).isEmpty(); }

    /** Where V-alt is over the tailnet: the app's own address. */
    static String server(Context c) {
        return c.getSharedPreferences("valt", Context.MODE_PRIVATE).getString("server", BuildConfig.VAULT_URL);
    }

    /** Joins the NAS if it hasn't (at most once a day when the NAS says no: this person hasn't the library), and
     *  keeps the job scheduled. Call it off the main thread, once V-alt has been reached. */
    static void ensure(Context c) {
        String base = server(c);
        if (base == null || base.isEmpty()) return;
        SharedPreferences p = prefs(c);
        if (!joined(c) && System.currentTimeMillis() - p.getLong("refused", 0) > DAY) {
            try {
                VaultApi.Answer a = VaultApi.post(base + "api/helpers/join",
                        new JSONObject().put("device", deviceName(c)).toString(), 8000, 15000);
                if (a.ok()) {
                    JSONObject j = new JSONObject(a.body);
                    p.edit().putString("key", j.getString("key")).putString("id", j.optString("id"))
                            .putString("lan", j.optString("lan")).putString("for", base).apply();
                } else {
                    p.edit().putLong("refused", System.currentTimeMillis()).apply();
                }
            } catch (Exception away) {
                // Not reachable now: tried again next time the app reaches V-alt.
            }
        }
        if (joined(c)) {
            refreshHome(c);
            schedule(c);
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

    /** Has Android run HelperJob whenever the device is idle on an unmetered network; HelperService decides the rest. */
    static void schedule(Context c) {
        JobScheduler js = c.getSystemService(JobScheduler.class);
        if (js.getPendingJob(JOB) != null) return;
        JobInfo.Builder b = new JobInfo.Builder(JOB, new ComponentName(c, HelperJob.class))
                .setRequiresDeviceIdle(true)
                .setRequiredNetworkType(JobInfo.NETWORK_TYPE_UNMETERED)
                .setPeriodic(60 * 60 * 1000L)
                .setPersisted(true);
        // Plugged in or not (on battery it works from 75%, HelperService decides); never at a low battery.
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
                .setMessage((MainActivity.onTV(a) ? "In standby, this TV" : "While it charges on Wi-Fi and isn't in use, this phone")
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
}
