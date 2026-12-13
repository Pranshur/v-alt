package io.github.pranshur.valt;

import android.app.Activity;
import android.app.Dialog;
import android.content.Intent;
import android.graphics.Bitmap;
import android.graphics.BitmapFactory;
import android.graphics.Color;
import android.graphics.Outline;
import android.graphics.Typeface;
import android.graphics.drawable.ColorDrawable;
import android.graphics.drawable.GradientDrawable;
import android.net.Uri;
import android.os.Bundle;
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

import org.json.JSONArray;
import org.json.JSONObject;

import java.io.File;
import java.util.ArrayList;
import java.util.LinkedHashMap;
import java.util.List;
import java.util.Locale;
import java.util.Map;

/**
 * Downloads: what's on the phone, ready to watch with no connection at all, and what's still coming,
 * with its progress. Films first, then each series with its episodes in order. Tap to play; ⋮ to pause or delete.
 */
public class DownloadsActivity extends Activity implements Downloads.Listener {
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
