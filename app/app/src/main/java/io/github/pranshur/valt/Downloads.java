package io.github.pranshur.valt;

import android.app.Activity;
import android.app.Dialog;
import android.app.Notification;
import android.app.NotificationChannel;
import android.app.NotificationManager;
import android.app.PendingIntent;
import android.app.Service;
import android.content.Context;
import android.content.Intent;
import android.content.pm.ServiceInfo;
import android.graphics.Bitmap;
import android.graphics.BitmapFactory;
import android.graphics.Color;
import android.graphics.Outline;
import android.graphics.Typeface;
import android.graphics.drawable.ColorDrawable;
import android.graphics.drawable.GradientDrawable;
import android.net.ConnectivityManager;
import android.net.Network;
import android.net.Uri;
import android.net.wifi.WifiManager;
import android.util.Log;
import android.os.Build;
import android.os.Bundle;
import android.os.Environment;
import android.os.Handler;
import android.os.IBinder;
import android.os.Looper;
import android.os.PowerManager;
import android.os.StatFs;
import android.text.TextUtils;
import android.util.TypedValue;
import android.view.Gravity;
import android.view.View;
import android.view.ViewGroup;
import android.view.ViewOutlineProvider;
import android.view.Window;
import android.view.WindowInsets;
import android.widget.FrameLayout;
import android.widget.ImageButton;
import android.widget.ImageView;
import android.widget.LinearLayout;
import android.widget.ProgressBar;
import android.widget.ScrollView;
import android.widget.TextView;
import io.github.pranshur.valt.MainActivity.IO;
import io.github.pranshur.valt.MainActivity.VaultApi;
import java.io.File;
import java.io.FileInputStream;
import java.io.FileOutputStream;
import java.io.IOException;
import java.io.InputStream;
import java.io.OutputStream;
import java.net.HttpURLConnection;
import java.nio.charset.StandardCharsets;
import java.util.ArrayList;
import java.util.LinkedHashMap;
import java.util.List;
import java.util.Locale;
import java.util.Map;
import java.util.concurrent.CopyOnWriteArrayList;
import org.json.JSONArray;
import org.json.JSONObject;



/**
 * Films and episodes kept on the phone, to watch with no connection. Each is a record:
 * {id, path, url, subtitleUrl, posterUrl, title, detail, show, season, episode, file, subtitleFile, posterFile,
 * total, done, state, error, position, duration, added}; state is queued, downloading, paused, waiting (for a
 * connection), done or failed. They live in the app's own storage, which goes with the app.
 *
 * Places reached while watching offline are kept here too, and given to V-alt when it's reachable again.
 */
public final class Downloads {
    static final String TAG = "valt-downloads";
    interface Listener { void changed(); }

    private static final Object lock = new Object();
    private static JSONArray items;
    private static final List<Listener> listeners = new CopyOnWriteArrayList<>();
    private static final Handler main = new Handler(Looper.getMainLooper());

    private Downloads() { }

    static File dir(Context c) {
        File d = c.getExternalFilesDir(Environment.DIRECTORY_MOVIES);
        if (d == null) d = new File(c.getFilesDir(), "movies");
        //noinspection ResultOfMethodCallIgnored
        d.mkdirs();
        return d;
    }

    private static File index(Context c) { return new File(c.getFilesDir(), "downloads.json"); }

    private static JSONArray all(Context c) {
        if (items == null) {
            items = new JSONArray();
            try (FileInputStream in = new FileInputStream(index(c))) {
                items = new JSONArray(new String(IO.readAll(in), StandardCharsets.UTF_8));
            } catch (Exception ignored) {
            }
            // A download the app was in the middle of when it was closed carries on.
            for (int i = 0; i < items.length(); i++) {
                JSONObject o = items.optJSONObject(i);
                if (o != null && "downloading".equals(o.optString("state"))) put(o, "state", "queued");
            }
        }
        return items;
    }

    private static void save(Context c) {
        try {
            File tmp = new File(c.getFilesDir(), "downloads.json.tmp");
            try (OutputStream out = new FileOutputStream(tmp)) { out.write(items.toString().getBytes(StandardCharsets.UTF_8)); }
            //noinspection ResultOfMethodCallIgnored
            tmp.renameTo(index(c));
        } catch (Exception ignored) {
        }
    }

    static void listen(Listener l) { listeners.add(l); }
    static void unlisten(Listener l) { listeners.remove(l); }

    private static void tell() {
        main.post(() -> { for (Listener l : listeners) l.changed(); });
    }

    private static void put(JSONObject o, String k, Object v) {
        try { o.put(k, v); } catch (Exception ignored) { }
    }

    /** Every download, newest first, as a copy. */
    static JSONArray list(Context c) {
        synchronized (lock) {
            try { return new JSONArray(all(c).toString()); } catch (Exception e) { return new JSONArray(); }
        }
    }

    static JSONObject get(Context c, String id) {
        synchronized (lock) {
            JSONArray a = all(c);
            for (int i = 0; i < a.length(); i++) {
                JSONObject o = a.optJSONObject(i);
                if (o != null && id.equals(o.optString("id"))) return o;
            }
            return null;
        }
    }

    /** Adds a film or episode, from what the page knows of it, and starts downloading. */
    static void add(Context c, JSONObject req) {
        String path = req.optString("path");
        if (path.isEmpty() || req.optString("url").isEmpty()) return;
        synchronized (lock) {
            JSONObject o = get(c, path);
            if (o != null) {
                Log.i(TAG, "[add] " + path + " is already here (" + o.optString("state") + ")");
                if ("failed".equals(o.optString("state")) || "paused".equals(o.optString("state"))) put(o, "state", "queued");
            } else {
                Log.i(TAG, "[add] queued " + path);
                o = new JSONObject();
                put(o, "id", path);
                put(o, "path", path);
                for (String k : new String[]{"url", "subtitleUrl", "posterUrl", "title", "detail", "show"}) put(o, k, req.optString(k, ""));
                put(o, "season", req.optInt("season", 0));
                put(o, "episode", req.optInt("episode", 0));
                String name = Integer.toHexString(path.hashCode()) + "-" + System.currentTimeMillis();
                String ext = path.contains(".") ? path.substring(path.lastIndexOf('.')).toLowerCase() : ".mkv";
                put(o, "file", new File(dir(c), name + ext).getPath());
                put(o, "total", 0L);
                put(o, "done", 0L);
                put(o, "state", "queued");
                put(o, "added", System.currentTimeMillis());
                // Newest first.
                JSONArray a = all(c), b = new JSONArray();
                b.put(o);
                for (int i = 0; i < a.length(); i++) b.put(a.opt(i));
                items = b;
            }
            save(c);
        }
        tell();
        c.startForegroundService(new Intent(c, DownloadService.class));
    }

    static void update(Context c, String id, JSONObject changes) {
        synchronized (lock) {
            JSONObject o = get(c, id);
            if (o == null) return;
            for (java.util.Iterator<String> k = changes.keys(); k.hasNext(); ) {
                String key = k.next();
                put(o, key, changes.opt(key));
            }
            save(c);
        }
        tell();
    }

    static void set(Context c, String id, String key, Object value) {
        JSONObject ch = new JSONObject();
        put(ch, key, value);
        update(c, id, ch);
    }

    static void pause(Context c, String id) {
        Log.i(TAG, "[pause] " + id);
        set(c, id, "state", "paused");
        DownloadService.cancel(id);
    }

    static void resume(Context c, String id) {
        Log.i(TAG, "[resume] " + id);
        set(c, id, "state", "queued");
        c.startForegroundService(new Intent(c, DownloadService.class));
    }

    /** Takes a download off the phone, files and all. */
    static void remove(Context c, String id) {
        Log.i(TAG, "[remove] " + id);
        DownloadService.cancel(id);
        synchronized (lock) {
            JSONArray a = all(c), b = new JSONArray();
            for (int i = 0; i < a.length(); i++) {
                JSONObject o = a.optJSONObject(i);
                if (o == null) continue;
                if (id.equals(o.optString("id"))) {
                    for (String k : new String[]{"file", "subtitleFile", "posterFile"}) {
                        String f = o.optString(k, "");
                        //noinspection ResultOfMethodCallIgnored
                        if (!f.isEmpty()) new File(f).delete();
                    }
                    File[] tp = new File(o.optString("file") + ".tp").listFiles();
                    if (tp != null) for (File f : tp) //noinspection ResultOfMethodCallIgnored
                        f.delete();
                    //noinspection ResultOfMethodCallIgnored
                    new File(o.optString("file") + ".tp").delete();
                } else {
                    b.put(o);
                }
            }
            items = b;
            save(c);
        }
        tell();
    }

    /** The next one waiting its turn, if any. */
    static JSONObject next(Context c) {
        synchronized (lock) {
            JSONArray a = all(c);
            // Oldest first, so they finish in the order they were asked for.
            for (int i = a.length() - 1; i >= 0; i--) {
                JSONObject o = a.optJSONObject(i);
                if (o != null && ("queued".equals(o.optString("state")) || "waiting".equals(o.optString("state")))) return o;
            }
            return null;
        }
    }

    static long bytesUsed(Context c) {
        long n = 0;
        File[] fs = dir(c).listFiles();
        if (fs != null) for (File f : fs) n += f.length();
        return n;
    }

    // ---- Where each was left, kept while offline ----

    /** Notes where a film or episode was left; given to V-alt now if it can be, later otherwise. */
    static void played(Context c, String base, String path, double position, double duration) {
        if (path == null || path.isEmpty()) return;
        synchronized (lock) {
            JSONObject o = get(c, path);
            if (o != null) {
                put(o, "position", position);
                put(o, "duration", duration);
                save(c);
            }
        }
        try {
            JSONArray pending = pending(c);
            JSONArray kept = new JSONArray();
            for (int i = 0; i < pending.length(); i++) {
                JSONObject p = pending.getJSONObject(i);
                if (!path.equals(p.optString("path"))) kept.put(p);
            }
            JSONObject p = new JSONObject();
            p.put("path", path);
            p.put("position", position);
            p.put("duration", duration);
            p.put("base", base == null ? "" : base);
            kept.put(p);
            c.getSharedPreferences("valt", Context.MODE_PRIVATE).edit().putString("pendingProgress", kept.toString()).apply();
        } catch (Exception ignored) {
        }
        sync(c);
    }

    private static JSONArray pending(Context c) {
        try {
            return new JSONArray(c.getSharedPreferences("valt", Context.MODE_PRIVATE).getString("pendingProgress", "[]"));
        } catch (Exception e) {
            return new JSONArray();
        }
    }

    private static final java.util.concurrent.ExecutorService syncer = java.util.concurrent.Executors.newSingleThreadExecutor();

    /** Gives V-alt every place it hasn't had yet; what it can't take now waits for next time. */
    static void sync(Context c) {
        Context app = c.getApplicationContext();
        syncer.execute(() -> {
            JSONArray p = pending(app), left = new JSONArray();
            String home = app.getSharedPreferences("valt", Context.MODE_PRIVATE).getString("server", BuildConfig.VAULT_URL);
            for (int i = 0; i < p.length(); i++) {
                JSONObject o = p.optJSONObject(i);
                if (o == null) continue;
                String base = o.optString("base", "");
                if (base.isEmpty()) base = home;
                if (!VaultApi.postTaken(base, "api/progress", "{\"path\":" + JSONObject.quote(o.optString("path")) + ",\"position\":" + o.optDouble("position")
                        + ",\"duration\":" + o.optDouble("duration") + ",\"device\":\"phone\"}")) left.put(o);
            }
            if (p.length() > 0) Log.i(TAG, "[sync] sent " + (p.length() - left.length()) + " of " + p.length() + " places watched offline");
            // Places noted while this ran stay too.
            synchronized (lock) {
                JSONArray now = pending(app);
                ArrayList<String> sent = new ArrayList<>();
                for (int i = 0; i < p.length(); i++) sent.add(p.optJSONObject(i).toString());
                for (int i = 0; i < now.length(); i++) if (!sent.contains(now.optJSONObject(i).toString())) left.put(now.opt(i));
                app.getSharedPreferences("valt", Context.MODE_PRIVATE).edit().putString("pendingProgress", left.toString()).apply();
            }
        });
    }

    /**
     * Downloads: what's on the phone, ready to watch with no connection at all, and what's still coming,
     * with its progress. Films first, then each series with its episodes in order. Tap to play; ⋮ to pause or delete.
     */
    public static class DownloadsActivity extends Activity implements Downloads.Listener {
        private static final int BG = Color.BLACK, TEXT = Color.WHITE, DIM = 0x99EBEBF5, FILL = 0xFF1C1C1E, ACCENT = 0xFF0A84FF, RED = 0xFFFF453A;

        private LinearLayout list;
        private TextView storage;
        private final Map<String, View> rows = new LinkedHashMap<>();
        private final Map<String, String> drawn = new LinkedHashMap<>();

        @Override
        protected void onCreate(Bundle saved) {
            super.onCreate(saved);
            getWindow().setStatusBarColor(BG);
            getWindow().setNavigationBarColor(BG);
            ScrollView scroll = new ScrollView(this);
            scroll.setBackgroundColor(BG);
            scroll.setFillViewport(true);
            LinearLayout page = new LinearLayout(this);
            page.setOrientation(LinearLayout.VERTICAL);
            page.setPadding(dp(20), dp(8), dp(20), dp(32));
            scroll.addView(page);
            scroll.setOnApplyWindowInsetsListener((v, in) -> {
                page.setPadding(dp(20), dp(8) + in.getSystemWindowInsetTop(), dp(20), dp(32) + in.getSystemWindowInsetBottom());
                return in;
            });

            LinearLayout top = new LinearLayout(this);
            top.setGravity(Gravity.CENTER_VERTICAL);
            ImageButton back = round(R.drawable.ic_back, "Back");
            back.setOnClickListener(v -> finish());
            top.addView(back);
            page.addView(top);

            TextView h = text("Downloads", 34, TEXT, true);
            h.setPadding(0, dp(10), 0, dp(2));
            page.addView(h);
            storage = text("", 14, DIM, false);
            page.addView(storage);

            list = new LinearLayout(this);
            list.setOrientation(LinearLayout.VERTICAL);
            list.setPadding(0, dp(14), 0, 0);
            page.addView(list);
            setContentView(scroll);
        }

        @Override
        protected void onResume() {
            super.onResume();
            Downloads.listen(this);
            rebuild();
            Downloads.sync(this);
        }

        @Override
        protected void onPause() {
            Downloads.unlisten(this);
            super.onPause();
        }

        @Override
        public void changed() {
            // Only what changed is redrawn, so progress moves smoothly without the list jumping.
            JSONArray all = Downloads.list(this);
            if (all.length() != rows.size()) { rebuild(); return; }
            for (int i = 0; i < all.length(); i++) {
                JSONObject o = all.optJSONObject(i);
                View row = rows.get(o.optString("id"));
                if (row == null) { rebuild(); return; }
                String key = o.optString("state") + o.optLong("done") + o.optDouble("position", 0) + o.optString("posterFile");
                if (!key.equals(drawn.get(o.optString("id")))) {
                    drawn.put(o.optString("id"), key);
                    fill(row, o);
                }
            }
            showStorage();
        }

        private void rebuild() {
            list.removeAllViews();
            rows.clear();
            drawn.clear();
            JSONArray all = Downloads.list(this);
            showStorage();
            if (all.length() == 0) {
                empty();
                return;
            }
            // Films, newest first; then each series, its episodes in order.
            List<JSONObject> films = new ArrayList<>();
            Map<String, List<JSONObject>> shows = new LinkedHashMap<>();
            for (int i = 0; i < all.length(); i++) {
                JSONObject o = all.optJSONObject(i);
                if (o.optString("show").isEmpty()) films.add(o);
                else shows.computeIfAbsent(o.optString("show"), k -> new ArrayList<>()).add(o);
            }
            if (!films.isEmpty()) {
                if (!shows.isEmpty()) list.addView(section("Films"));
                for (JSONObject o : films) list.addView(row(o));
            }
            for (Map.Entry<String, List<JSONObject>> e : shows.entrySet()) {
                list.addView(section(e.getKey()));
                List<JSONObject> eps = e.getValue();
                eps.sort((a, b) -> a.optInt("season") != b.optInt("season") ? a.optInt("season") - b.optInt("season") : a.optInt("episode") - b.optInt("episode"));
                for (JSONObject o : eps) list.addView(row(o));
            }
        }

        private void showStorage() {
            long used = Downloads.bytesUsed(this);
            long free = new StatFs(Downloads.dir(this).getPath()).getAvailableBytes();
            storage.setText(size(used) + " on this phone · " + size(free) + " free");
        }

        private void empty() {
            LinearLayout box = new LinearLayout(this);
            box.setOrientation(LinearLayout.VERTICAL);
            box.setGravity(Gravity.CENTER_HORIZONTAL);
            box.setPadding(dp(12), dp(90), dp(12), 0);
            ImageView icon = new ImageView(this);
            icon.setImageResource(R.drawable.ic_download);
            icon.setAlpha(0.5f);
            box.addView(icon, new LinearLayout.LayoutParams(dp(56), dp(56)));
            TextView t = text("No downloads yet", 20, TEXT, true);
            t.setGravity(Gravity.CENTER);
            t.setPadding(0, dp(16), 0, dp(8));
            box.addView(t);
            TextView s = text("Tap Download on a film or episode in V-alt, and watch it here anywhere, with no connection.", 15, DIM, false);
            s.setGravity(Gravity.CENTER);
            box.addView(s);
            list.addView(box);
        }

        private TextView section(String name) {
            TextView t = text(name, 20, TEXT, true);
            t.setPadding(0, dp(22), 0, dp(10));
            t.setSingleLine(true);
            t.setEllipsize(TextUtils.TruncateAt.END);
            return t;
        }

        // A row: poster (with how much has been watched along its foot), title, what's happening, and its menu.
        private View row(JSONObject o) {
            LinearLayout r = new LinearLayout(this);
            r.setGravity(Gravity.CENTER_VERTICAL);
            r.setPadding(0, dp(7), 0, dp(7));
            r.setBackground(getDrawable(android.R.drawable.list_selector_background));

            FrameLayout poster = new FrameLayout(this);
            poster.setBackground(roundRect(FILL, 10));
            poster.setClipToOutline(true);
            poster.setOutlineProvider(new ViewOutlineProvider() {
                @Override public void getOutline(View v, Outline out) { out.setRoundRect(0, 0, v.getWidth(), v.getHeight(), dp(10)); }
            });
            ImageView img = new ImageView(this);
            img.setScaleType(ImageView.ScaleType.CENTER_CROP);
            img.setTag("img");
            poster.addView(img, new FrameLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.MATCH_PARENT));
            ImageView play = new ImageView(this);
            play.setImageResource(R.drawable.ic_play);
            play.setTag("play");
            play.setPadding(dp(8), dp(8), dp(8), dp(8));
            play.setBackground(roundRect(0x99000000, 18));
            poster.addView(play, new FrameLayout.LayoutParams(dp(36), dp(36), Gravity.CENTER));
            ProgressBar watched = new ProgressBar(this, null, android.R.attr.progressBarStyleHorizontal);
            watched.setTag("watched");
            watched.setMax(1000);
            watched.setProgressTintList(android.content.res.ColorStateList.valueOf(RED));
            watched.setProgressBackgroundTintList(android.content.res.ColorStateList.valueOf(0x66FFFFFF));
            poster.addView(watched, new FrameLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, dp(4), Gravity.BOTTOM));
            r.addView(poster, new LinearLayout.LayoutParams(dp(o.optString("show").isEmpty() ? 72 : 112), dp(o.optString("show").isEmpty() ? 108 : 63)));

            LinearLayout words = new LinearLayout(this);
            words.setOrientation(LinearLayout.VERTICAL);
            words.setPadding(dp(14), 0, dp(6), 0);
            TextView title = text("", 16, TEXT, true);
            title.setTag("title");
            title.setMaxLines(2);
            title.setEllipsize(TextUtils.TruncateAt.END);
            words.addView(title);
            TextView line = text("", 13, DIM, false);
            line.setTag("line");
            line.setPadding(0, dp(3), 0, 0);
            words.addView(line);
            ProgressBar bar = new ProgressBar(this, null, android.R.attr.progressBarStyleHorizontal);
            bar.setTag("bar");
            bar.setMax(1000);
            bar.setProgressTintList(android.content.res.ColorStateList.valueOf(ACCENT));
            bar.setProgressBackgroundTintList(android.content.res.ColorStateList.valueOf(0x33FFFFFF));
            LinearLayout.LayoutParams bp = new LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, dp(4));
            bp.topMargin = dp(8);
            words.addView(bar, bp);
            r.addView(words, new LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, 1));

            ImageButton more = round(R.drawable.ic_more_vert, "More");
            more.setBackground(null);
            more.setOnClickListener(v -> menu(o.optString("id")));
            r.addView(more);

            String id = o.optString("id");
            r.setOnClickListener(v -> tap(id));
            r.setOnLongClickListener(v -> { menu(id); return true; });
            rows.put(id, r);
            fill(r, o);
            return r;
        }

        private void fill(View r, JSONObject o) {
            String state = o.optString("state");
            boolean done = "done".equals(state);
            ((TextView) r.findViewWithTag("title")).setText(label(o));
            TextView line = r.findViewWithTag("line");
            ProgressBar bar = r.findViewWithTag("bar");
            long total = o.optLong("total"), got = o.optLong("done");
            int pct = total > 0 ? (int) (got * 100 / total) : 0;
            line.setTextColor(DIM);
            switch (state) {
                case "done":
                    line.setText(watchedLine(o) + size(total));
                    break;
                case "downloading":
                    line.setText(total > 0 ? "Downloading · " + pct + "% · " + size(got) + " of " + size(total) : "Downloading…");
                    break;
                case "waiting":
                    line.setText("Waiting for a connection · " + pct + "%");
                    break;
                case "paused":
                    line.setText("Paused · " + pct + "%");
                    break;
                case "failed":
                    line.setText(o.optString("error", "Couldn't download it."));
                    line.setTextColor(RED);
                    break;
                default:
                    line.setText("Waiting to download");
            }
            bar.setVisibility(done ? View.GONE : View.VISIBLE);
            bar.setProgress(total > 0 ? (int) (got * 1000 / total) : 0);
            r.findViewWithTag("play").setVisibility(done ? View.VISIBLE : View.GONE);
            ProgressBar watched = r.findViewWithTag("watched");
            double dur = o.optDouble("duration", 0), pos = o.optDouble("position", 0);
            watched.setVisibility(done && dur > 0 && pos > 5 ? View.VISIBLE : View.GONE);
            watched.setProgress(dur > 0 ? (int) (pos * 1000 / dur) : 0);
            ImageView img = r.findViewWithTag("img");
            String pf = o.optString("posterFile", "");
            if (!pf.isEmpty() && img.getDrawable() == null) {
                BitmapFactory.Options opt = new BitmapFactory.Options();
                opt.inSampleSize = 2;
                Bitmap b = BitmapFactory.decodeFile(pf, opt);
                if (b != null) img.setImageBitmap(b);
            }
            r.setAlpha("failed".equals(state) ? 0.8f : 1f);
        }

        private static String label(JSONObject o) {
            String t = o.optString("title");
            if (!o.optString("show").isEmpty() && o.optInt("episode") > 0) {
                String se = o.optInt("season") > 0 ? "S" + o.optInt("season") + " E" + o.optInt("episode") : "Episode " + o.optInt("episode");
                return t.isEmpty() ? se : se + " · " + t;
            }
            return t;
        }

        private static String watchedLine(JSONObject o) {
            double dur = o.optDouble("duration", 0), pos = o.optDouble("position", 0);
            if (dur <= 0 || pos < 5) return "";
            if (dur - pos < 180) return "Watched · ";
            long left = Math.round((dur - pos) / 60);
            return (left >= 60 ? left / 60 + "h " + left % 60 + "m" : left + "m") + " left · ";
        }

        private void tap(String id) {
            JSONObject o = Downloads.get(this, id);
            if (o == null) return;
            switch (o.optString("state")) {
                case "done": play(o); break;
                case "downloading": case "queued": Downloads.pause(this, id); break;
                default: Downloads.resume(this, id);
            }
        }

        // ⋮: what can be done with it, as a sheet from the bottom.
        private void menu(String id) {
            JSONObject o = Downloads.get(this, id);
            if (o == null) return;
            Dialog d = new Dialog(this);
            d.requestWindowFeature(Window.FEATURE_NO_TITLE);
            LinearLayout s = new LinearLayout(this);
            s.setOrientation(LinearLayout.VERTICAL);
            s.setPadding(dp(8), dp(18), dp(8), dp(18));
            s.setBackground(getDrawable(R.drawable.sheet));
            TextView t = text(label(o), 17, TEXT, true);
            t.setPadding(dp(16), 0, dp(16), dp(10));
            t.setSingleLine(true);
            t.setEllipsize(TextUtils.TruncateAt.END);
            s.addView(t);
            String state = o.optString("state");
            if ("done".equals(state)) s.addView(item(R.drawable.ic_play, "Play", TEXT, () -> { d.dismiss(); play(o); }));
            else if ("downloading".equals(state) || "queued".equals(state)) s.addView(item(R.drawable.ic_pause, "Pause download", TEXT, () -> { d.dismiss(); Downloads.pause(this, id); }));
            else s.addView(item(R.drawable.ic_download, "Resume download", TEXT, () -> { d.dismiss(); Downloads.resume(this, id); }));
            s.addView(item(R.drawable.ic_delete, "done".equals(state) ? "Delete download" : "Cancel download", RED, () -> { d.dismiss(); Downloads.remove(this, id); }));
            d.setContentView(s);
            Window w = d.getWindow();
            if (w != null) {
                w.setBackgroundDrawable(new ColorDrawable(Color.TRANSPARENT));
                w.setGravity(Gravity.BOTTOM);
                w.setLayout(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT);
                w.getAttributes().windowAnimations = android.R.style.Animation_InputMethod;
                w.getDecorView().setPadding(dp(10), 0, dp(10), dp(14));
            }
            d.show();
        }

        private View item(int icon, String name, int color, Runnable run) {
            LinearLayout r = new LinearLayout(this);
            r.setGravity(Gravity.CENTER_VERTICAL);
            r.setPadding(dp(16), dp(14), dp(16), dp(14));
            r.setBackground(getDrawable(android.R.drawable.list_selector_background));
            ImageView i = new ImageView(this);
            i.setImageResource(icon);
            i.setColorFilter(color);
            r.addView(i, new LinearLayout.LayoutParams(dp(22), dp(22)));
            TextView t = text(name, 16, color, false);
            t.setPadding(dp(16), 0, 0, 0);
            r.addView(t);
            r.setOnClickListener(v -> run.run());
            return r;
        }

        // Plays it from the phone, from where it was left; a series goes on to the next episode that's downloaded.
        private void play(JSONObject o) {
            try {
                JSONObject item = asItem(o);
                JSONArray queue = new JSONArray();
                if (!o.optString("show").isEmpty()) {
                    JSONArray all = Downloads.list(this);
                    List<JSONObject> eps = new ArrayList<>();
                    for (int i = 0; i < all.length(); i++) {
                        JSONObject x = all.optJSONObject(i);
                        if (o.optString("show").equals(x.optString("show")) && "done".equals(x.optString("state"))) eps.add(x);
                    }
                    eps.sort((a, b) -> a.optInt("season") != b.optInt("season") ? a.optInt("season") - b.optInt("season") : a.optInt("episode") - b.optInt("episode"));
                    boolean after = false;
                    for (JSONObject x : eps) {
                        if (after) queue.put(asItem(x));
                        if (x.optString("id").equals(o.optString("id"))) after = true;
                    }
                }
                double dur = o.optDouble("duration", 0), pos = o.optDouble("position", 0);
                double start = dur > 0 && dur - pos < 180 ? 0 : pos;
                String base = getSharedPreferences("valt", MODE_PRIVATE).getString("server", BuildConfig.VAULT_URL);
                startActivity(new Intent(this, PlayerActivity.class)
                        .putExtra("item", item.toString())
                        .putExtra("queue", queue.toString())
                        .putExtra("base", base)
                        .putExtra("start", start)
                        .putExtra("offline", true));
            } catch (Exception ignored) {
            }
        }

        private static JSONObject asItem(JSONObject o) throws Exception {
            JSONObject i = new JSONObject();
            i.put("url", Uri.fromFile(new File(o.optString("file"))).toString());
            String sub = o.optString("subtitleFile", "");
            i.put("subtitle", sub.isEmpty() ? "" : Uri.fromFile(new File(sub)).toString());
            i.put("title", label(o));
            i.put("detail", o.optString("show").isEmpty() ? o.optString("detail") : o.optString("show"));
            i.put("path", o.optString("path"));
            i.put("trick", o.optString("trickDir", ""));
            return i;
        }

        // ---- Small pieces ----

        private ImageButton round(int icon, String name) {
            ImageButton b = new ImageButton(this);
            b.setImageResource(icon);
            b.setContentDescription(name);
            b.setBackground(roundRect(FILL, 22));
            b.setLayoutParams(new LinearLayout.LayoutParams(dp(44), dp(44)));
            return b;
        }

        private TextView text(String s, int sp, int color, boolean bold) {
            TextView t = new TextView(this);
            t.setText(s);
            t.setTextSize(TypedValue.COMPLEX_UNIT_SP, sp);
            t.setTextColor(color);
            if (bold) t.setTypeface(Typeface.create("sans-serif", Typeface.BOLD));
            return t;
        }

        private GradientDrawable roundRect(int color, int radius) {
            GradientDrawable g = new GradientDrawable();
            g.setColor(color);
            g.setCornerRadius(dp(radius));
            return g;
        }

        private int dp(int v) { return Math.round(v * getResources().getDisplayMetrics().density); }

        static String size(long b) {
            if (b < 1 << 20) return Math.max(0, b / 1024) + " KB";
            if (b < 1L << 30) return String.format(Locale.US, "%.0f MB", b / 1048576.0);
            return String.format(Locale.US, "%.1f GB", b / 1073741824.0);
        }
    }

    /**
     * Downloads films and episodes one at a time, carrying on with the app closed and picking up where it stopped when
     * the connection comes back. Its progress shows in the app's Downloads; Android asks for a notification while it
     * works in the background, kept to one quiet line.
     */
    public static class DownloadService extends Service {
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
                        Log.i(TAG, "[fetch] " + id + " stopped (paused or removed)");
                    } catch (IOException e) {
                        // No connection (Tailscale off, out of range): waits for one, then carries on.
                        Log.w(TAG, "[fetch] " + id + " failed (" + (failures + 1) + " in a row): " + e);
                        if (!online()) {
                            Log.i(TAG, "[fetch] no connection: waiting for one");
                            Downloads.set(this, id, "state", "waiting");
                            waiting = true;
                            break;
                        }
                        if (++failures >= 3) {
                            JSONObject ch = new JSONObject();
                            try { ch.put("state", "failed"); ch.put("error", "Couldn't download it. Try again in a while."); } catch (Exception ignored) { }
                            Downloads.update(this, id, ch);
                            Log.e(TAG, "[fetch] " + id + " gave up after 3 tries");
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
            long started = System.currentTimeMillis(), from = have;
            Log.i(TAG, "[fetch] " + id + (have > 0 ? " picking up at " + DownloadsActivity.size(have) : " starting"));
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
            } catch (Exception e) {
                Log.w(TAG, "[fetch] " + id + ": subtitles or poster not fetched: " + e);
            }
            Downloads.update(this, id, ch);
            double secs = Math.max(1, (System.currentTimeMillis() - started) / 1000.0);
            Log.i(TAG, String.format(java.util.Locale.ROOT, "[fetch] %s done: %s in %.0f s (%.1f MB/s)", id, DownloadsActivity.size(file.length()), secs, (file.length() - from) / secs / 1e6));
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

    /**
     * One notification while the NAS is working for this person: uploads from this phone (the page tells it how far,
     * through the bridge) and films downloading to the NAS (asked of the NAS every few seconds). As a foreground
     * service it also keeps the app alive, so uploads carry on with the screen off or another app open. It ends by
     * itself when nothing is going.
     */
    public static class NasWork extends Service {
        private static final String CHANNEL = "nas-work";
        private static final int ID = 9;
        private static final String TAG = "valt-work";
        static volatile boolean running;
        // Uploads, as the page last said: active, title line, detail line, 0..1, and when it said so.
        private static volatile boolean upActive;
        private static volatile String upTitle = "", upText = "";
        private static volatile double upDone;
        private static volatile long upAt;
        private static volatile boolean watchNas;
        private volatile String nasTitle = "", nasText = "";
        private volatile double nasDone = -1;

        /** The page's word on its uploads: {active, index, count, name, meta, progress, paused, waiting}. */
        static void uploads(Context c, String json) {
            try {
                JSONObject o = new JSONObject(json);
                upActive = o.optBoolean("active");
                int index = o.optInt("index"), count = o.optInt("count");
                double p = Math.min(1, Math.max(0, o.optDouble("progress", 0)));
                upTitle = count > 1 ? "Uploading " + index + " of " + count : "Uploading";
                String name = o.optString("name", "");
                name = name.substring(name.lastIndexOf('/') + 1);
                String meta = o.optBoolean("paused") ? "Paused" : o.optBoolean("waiting") ? o.optString("meta", "Waiting") : (int) (p * 100) + "%";
                upText = name.isEmpty() ? meta : name + " · " + meta;
                upDone = count > 0 ? Math.min(1, (Math.max(index, 1) - 1 + p) / count) : p;
                upAt = System.currentTimeMillis();
                if (upActive) start(c);
            } catch (Exception e) {
                Log.w(TAG, "[uploads] " + e);
            }
        }

        /** Films are downloading to the NAS: watch them until they're in. */
        static void nasDownloading(Context c) {
            watchNas = true;
            start(c);
        }

        /** The page is gone (the app closed): its uploads stopped with it. */
        static void pageGone() { upActive = false; }

        private static void start(Context c) {
            if (running) return;
            try {
                c.startForegroundService(new Intent(c, NasWork.class));
            } catch (Exception notAllowed) {
                Log.i(TAG, "[start] Android held it back: " + notAllowed);
            }
        }

        @Override
        public IBinder onBind(Intent i) { return null; }

        @Override
        public int onStartCommand(Intent intent, int flags, int startId) {
            NotificationManager nm = getSystemService(NotificationManager.class);
            NotificationChannel ch = new NotificationChannel(CHANNEL, "NAS working", NotificationManager.IMPORTANCE_LOW);
            ch.setShowBadge(false);
            ch.setSound(null, null);
            nm.createNotificationChannel(ch);
            Notification n = note("V-alt", "Working", -1);
            if (Build.VERSION.SDK_INT >= 29) startForeground(ID, n, ServiceInfo.FOREGROUND_SERVICE_TYPE_DATA_SYNC);
            else startForeground(ID, n);
            if (!running) {
                running = true;
                new Thread(this::loop, "valt-work").start();
                Log.i(TAG, "[start] uploads " + upActive + ", NAS downloads " + watchNas);
            }
            return START_NOT_STICKY;
        }

        private void loop() {
            long lastAsked = 0;
            try {
                while (true) {
                    // A page that went quiet for a minute mid-upload is gone (closed, or the app was stopped).
                    if (upActive && System.currentTimeMillis() - upAt > 60_000) upActive = false;
                    if (watchNas && System.currentTimeMillis() - lastAsked > 5000) {
                        lastAsked = System.currentTimeMillis();
                        askNas();
                    }
                    if (!upActive && !watchNas) break;
                    show();
                    Thread.sleep(1000);
                }
            } catch (InterruptedException ignored) {
            } finally {
                running = false;
                Log.i(TAG, "[stop] nothing going");
                stopForeground(STOP_FOREGROUND_REMOVE);
                stopSelf();
            }
        }

        // What's downloading to the NAS: every film still on its way, weighted by size.
        private void askNas() {
            String base = getSharedPreferences("valt", MODE_PRIVATE).getString("server", BuildConfig.VAULT_URL);
            try {
                JSONArray list = new JSONObject(VaultApi.get(base + "api/torrents", 8000, 15000)).optJSONArray("torrents");
                long size = 0, eta = 0;
                double got = 0;
                List<String> names = new ArrayList<>();
                boolean paused = true;
                for (int i = 0; list != null && i < list.length(); i++) {
                    JSONObject t = list.getJSONObject(i);
                    double p = t.optDouble("progress", 0);
                    if (p >= 1 || !t.optString("error", "").isEmpty()) continue;
                    long sz = Math.max(t.optLong("size", 0), 1);
                    size += sz;
                    got += p * sz;
                    eta = Math.max(eta, t.optLong("eta", -1));
                    if (t.optInt("status") != 0) paused = false;
                    names.add(t.optString("name", "A film"));
                }
                if (names.isEmpty()) {
                    watchNas = false;
                    nasDone = -1;
                    return;
                }
                nasDone = got / size;
                nasTitle = names.size() == 1 ? "Downloading to your NAS" : "Downloading " + names.size() + " to your NAS";
                String left = paused ? "Paused" : eta < 0 ? "" : eta < 60 ? "under a minute left" : eta < 3600 ? (eta / 60) + " min left" : (eta / 3600) + " h " + (eta % 3600 / 60) + " min left";
                String pct = (int) (nasDone * 100) + "%";
                nasText = (names.size() == 1 ? names.get(0) + " · " : "") + pct + (left.isEmpty() ? "" : " · " + left);
            } catch (Exception away) {
                // The NAS is away: keep what it last said, and ask again.
                Log.i(TAG, "[nas] " + away);
            }
        }

        private long lastNote;
        private void show() {
            long now = System.currentTimeMillis();
            if (now - lastNote < 2000) return;
            lastNote = now;
            Notification n;
            if (upActive) {
                String also = watchNas && nasDone >= 0 ? " · NAS downloading " + (int) (nasDone * 100) + "%" : "";
                n = note(upTitle, upText + also, upDone);
            } else if (nasDone >= 0) {
                n = note(nasTitle, nasText, nasDone);
            } else {
                n = note("V-alt", "Checking your NAS", -1);
            }
            getSystemService(NotificationManager.class).notify(ID, n);
        }

        private Notification note(String title, String text, double done) {
            PendingIntent open = PendingIntent.getActivity(this, 1, new Intent(this, MainActivity.class), PendingIntent.FLAG_IMMUTABLE);
            Notification.Builder b = new Notification.Builder(this, CHANNEL)
                    .setSmallIcon(upActive ? R.drawable.ic_upload : R.drawable.ic_download)
                    .setContentTitle(title)
                    .setContentText(text)
                    .setOngoing(true)
                    .setOnlyAlertOnce(true)
                    .setContentIntent(open);
            b.setProgress(100, done < 0 ? 0 : (int) (done * 100), done < 0);
            return b.build();
        }
    }
}
