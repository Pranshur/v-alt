package io.github.pranshur.valt;

import android.content.Context;
import android.content.Intent;
import android.os.Environment;
import android.os.Handler;
import android.os.Looper;

import org.json.JSONArray;
import org.json.JSONObject;

import java.io.File;
import java.io.FileInputStream;
import java.io.FileOutputStream;
import java.io.OutputStream;
import java.nio.charset.StandardCharsets;
import java.util.ArrayList;
import java.util.List;
import java.util.concurrent.CopyOnWriteArrayList;

/**
 * Films and episodes kept on the phone, to watch with no connection. Each is a record:
 * {id, path, url, subtitleUrl, posterUrl, title, detail, show, season, episode, file, subtitleFile, posterFile,
 * total, done, state, error, position, duration, added}; state is queued, downloading, paused, waiting (for a
 * connection), done or failed. They live in the app's own storage, which goes with the app.
 *
 * Places reached while watching offline are kept here too, and given to V-alt when it's reachable again.
 */
final class Downloads {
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
                if ("failed".equals(o.optString("state")) || "paused".equals(o.optString("state"))) put(o, "state", "queued");
            } else {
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
        set(c, id, "state", "paused");
        DownloadService.cancel(id);
    }

    static void resume(Context c, String id) {
        set(c, id, "state", "queued");
        c.startForegroundService(new Intent(c, DownloadService.class));
    }

    /** Takes a download off the phone, files and all. */
    static void remove(Context c, String id) {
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
}
