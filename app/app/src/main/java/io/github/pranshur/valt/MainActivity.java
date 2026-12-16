package io.github.pranshur.valt;

import android.app.Activity;
import android.app.DownloadManager;
import android.content.ActivityNotFoundException;
import android.content.Intent;
import android.graphics.Color;
import android.net.Uri;
import android.os.Bundle;
import android.os.Environment;
import android.view.View;
import android.view.ViewGroup;
import android.webkit.JavascriptInterface;
import android.webkit.URLUtil;
import android.webkit.ValueCallback;
import android.webkit.WebChromeClient;
import android.webkit.WebResourceError;
import android.webkit.WebResourceRequest;
import android.webkit.WebSettings;
import android.webkit.WebView;
import android.webkit.WebViewClient;
import android.widget.FrameLayout;
import android.widget.Toast;

import org.json.JSONObject;

import java.lang.ref.WeakReference;

/**
 * Vault, as on the web: the NAS's own pages, so every update to them is here at once. What the app adds is the
 * player: films and episodes play in VLC, built in, which plays every kind of file on the phone itself.
 */
public class MainActivity extends Activity implements Downloads.Listener {
    private static final int PICK_FILES = 1, ASK_NOTICES = 2;
    // The player reports how far someone got here, for the page to keep.
    static WeakReference<MainActivity> current = new WeakReference<>(null);

    private WebView web;
    private FrameLayout root;
    private ValueCallback<Uri[]> picking;
    private View fullscreen;
    private WebChromeClient.CustomViewCallback fullscreenDone;
    // Which V-alt this app opens: set from a link the web app gives (valt://connect?u=...), on the setup screen, or
    // preset in the build. Only that server's pages and files are ever opened in the app.
    private String home = "";
    private String host = "";

    private void useServer(String url) {
        home = url.endsWith("/") ? url : url + "/";
        host = Uri.parse(home).getHost();
        getSharedPreferences("valt", MODE_PRIVATE).edit().putString("server", home).apply();
    }

    // Only https, but for test builds talking to a V-alt on the computer they're built on.
    private static boolean secure(String scheme) {
        return "https".equals(scheme) || BuildConfig.DEBUG && "http".equals(scheme);
    }

    // A V-alt address someone gave: https, and a real host name.
    private static String serverFrom(String text) {
        if (text == null) return null;
        text = text.trim();
        if (!text.contains("://")) text = "https://" + text;
        Uri u = Uri.parse(text);
        if (!secure(u.getScheme()) || u.getHost() == null || !u.getHost().contains(".")) return null;
        return u.getScheme() + "://" + u.getHost() + (u.getPort() > 0 ? ":" + u.getPort() : "") + "/";
    }

    @Override
    protected void onCreate(Bundle saved) {
        super.onCreate(saved);
        if (BuildConfig.DEBUG) WebView.setWebContentsDebuggingEnabled(true);
        current = new WeakReference<>(this);
        root = new FrameLayout(this);
        root.setBackgroundColor(Color.BLACK);
        web = new WebView(this);
        web.setBackgroundColor(Color.BLACK);
        root.addView(web, new FrameLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.MATCH_PARENT));
        setContentView(root);

        WebSettings s = web.getSettings();
        s.setJavaScriptEnabled(true);
        s.setDomStorageEnabled(true);
        s.setMediaPlaybackRequiresUserGesture(false);
        s.setAllowFileAccess(false);
        s.setMixedContentMode(WebSettings.MIXED_CONTENT_NEVER_ALLOW);
        // The page knows it's in the app by this, as well as by the bridge.
        s.setUserAgentString(s.getUserAgentString() + " VaultApp/" + BuildConfig.VERSION_CODE);
        web.addJavascriptInterface(new Bridge(), "VaultApp");

        web.setWebViewClient(new WebViewClient() {
            @Override
            public boolean shouldOverrideUrlLoading(WebView view, WebResourceRequest req) {
                Uri u = req.getUrl();
                if (host.equals(u.getHost()) && secure(u.getScheme())) return false;
                // Anything else opens where it belongs: other sites in the browser, intents in their app.
                try {
                    Intent i = "intent".equals(u.getScheme())
                            ? Intent.parseUri(u.toString(), Intent.URI_INTENT_SCHEME)
                            : new Intent(Intent.ACTION_VIEW, u);
                    startActivity(i);
                } catch (Exception e) {
                    Toast.makeText(MainActivity.this, "Nothing on this phone opens that.", Toast.LENGTH_SHORT).show();
                }
                return true;
            }

            @Override
            public void onReceivedError(WebView view, WebResourceRequest req, WebResourceError err) {
                if (req.isForMainFrame()) offline();
            }

            @Override
            public void onPageFinished(WebView view, String url) {
                // V-alt reached: places watched offline go to it, and anything new to say is said.
                if (url != null && url.startsWith(home)) {
                    Downloads.sync(MainActivity.this);
                    new Thread(() -> NoticeJob.check(MainActivity.this)).start();
                    new Thread(() -> {
                        Lender.ensure(MainActivity.this);
                        runOnUiThread(() -> { if (!isFinishing()) Lender.askToRun(MainActivity.this); });
                    }).start();
                }
            }
        });

        web.setWebChromeClient(new WebChromeClient() {
            // Uploading: the phone's own picker, several files at once.
            @Override
            public boolean onShowFileChooser(WebView view, ValueCallback<Uri[]> callback, FileChooserParams params) {
                if (picking != null) picking.onReceiveValue(null);
                picking = callback;
                Intent i = new Intent(Intent.ACTION_GET_CONTENT);
                i.addCategory(Intent.CATEGORY_OPENABLE);
                i.setType("*/*");
                String[] types = params.getAcceptTypes();
                if (types != null && types.length > 0 && !types[0].isEmpty()) i.putExtra(Intent.EXTRA_MIME_TYPES, types);
                i.putExtra(Intent.EXTRA_ALLOW_MULTIPLE, params.getMode() == FileChooserParams.MODE_OPEN_MULTIPLE);
                try {
                    startActivityForResult(Intent.createChooser(i, null), PICK_FILES);
                } catch (ActivityNotFoundException e) {
                    picking = null;
                    return false;
                }
                return true;
            }

            // A video the page plays itself, full screen.
            @Override
            public void onShowCustomView(View view, CustomViewCallback done) {
                fullscreen = view;
                fullscreenDone = done;
                root.addView(view, new FrameLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.MATCH_PARENT));
                web.setVisibility(View.GONE);
            }

            @Override
            public void onHideCustomView() {
                leaveFullscreen();
            }
        });

        // Downloads go to the phone's Downloads, through the same private connection.
        web.setDownloadListener((url, agent, disposition, mime, length) -> {
            try {
                String name = URLUtil.guessFileName(url, disposition, mime);
                DownloadManager.Request r = new DownloadManager.Request(Uri.parse(url));
                r.setTitle(name);
                r.setMimeType(mime);
                r.addRequestHeader("User-Agent", agent);
                r.setNotificationVisibility(DownloadManager.Request.VISIBILITY_VISIBLE_NOTIFY_COMPLETED);
                r.setDestinationInExternalPublicDir(Environment.DIRECTORY_DOWNLOADS, name);
                ((DownloadManager) getSystemService(DOWNLOAD_SERVICE)).enqueue(r);
                Toast.makeText(this, "Downloading " + name, Toast.LENGTH_SHORT).show();
            } catch (Exception e) {
                Toast.makeText(this, "That couldn't be downloaded.", Toast.LENGTH_SHORT).show();
            }
        });

        String preset = getSharedPreferences("valt", MODE_PRIVATE).getString("server", BuildConfig.VAULT_URL);
        String linked = linkedServer(getIntent());
        if (linked != null) useServer(linked);
        else if (preset != null && !preset.isEmpty()) useServer(preset);
        if (home.isEmpty()) setup(null);
        // Brought back after Android closed it in the background: where it was, or V-alt afresh when that can't be had
        // (a blank page otherwise).
        else if (saved != null && web.restoreState(saved) != null && web.copyBackForwardList().getSize() > 0) { }
        else if (getIntent().getData() != null && secure(getIntent().getData().getScheme()) && host.equals(getIntent().getData().getHost())) web.loadUrl(getIntent().getData().toString());
        else web.loadUrl(startPage());
    }

    // The link the web app opens the app with, carrying its address.
    private static String linkedServer(Intent i) {
        Uri d = i == null ? null : i.getData();
        return d != null && "valt".equals(d.getScheme()) && "connect".equals(d.getHost()) ? serverFrom(d.getQueryParameter("u")) : null;
    }

    @Override
    protected void onNewIntent(Intent i) {
        super.onNewIntent(i);
        String linked = linkedServer(i);
        if (linked != null) {
            useServer(linked);
            web.loadUrl(startPage());
        } else if (i.getData() != null && secure(i.getData().getScheme()) && host.equals(i.getData().getHost())) {
            web.loadUrl(i.getData().toString()); // a notification's page
        }
    }

    // First start, with no address yet: one field for it.
    private void setup(String problem) {
        String page = "<html><head><meta name=viewport content='width=device-width,initial-scale=1'><style>"
                + "body{margin:0;min-height:100vh;display:grid;place-content:center;gap:14px;text-align:center;background:#000;color:#fff;"
                + "font:16px -apple-system,Roboto,sans-serif;padding:0 28px}p{margin:0;color:rgba(235,235,245,.6);line-height:1.45}"
                + "h1{margin:0;font-size:24px}input{width:100%;box-sizing:border-box;padding:14px 16px;border-radius:14px;border:0;background:#1c1c1e;color:#fff;font-size:16px}"
                + "button{padding:14px 26px;border:0;border-radius:999px;background:#0a84ff;color:#fff;font-size:16px;font-weight:600}.err{color:#ff453a}"
                + "</style></head><body><h1>Connect to your V-alt</h1><p>Its address, as you open it in your browser.</p>"
                + "<input id=u type=url inputmode=url autocapitalize=off autocorrect=off placeholder='nas.your-tailnet.ts.net'>"
                + (problem == null ? "" : "<p class=err>" + problem + "</p>")
                + "<div><button onclick=\"VaultApp.connect(document.getElementById('u').value)\">Connect</button></div>"
                + "<p>Tip: open V-alt in your browser and tap <b>Open the app</b>: it connects by itself.</p></body></html>";
        web.loadDataWithBaseURL("https://setup.invalid/", page, "text/html", "utf-8", null);
    }

    // Can't reach the NAS: most often Tailscale is off.
    private void offline() {
        String page = "<html><head><meta name=viewport content='width=device-width,initial-scale=1'><style>"
                + "body{margin:0;height:100vh;display:grid;place-content:center;gap:14px;text-align:center;background:#000;color:#fff;"
                + "font:16px -apple-system,Roboto,sans-serif;padding:0 32px}p{margin:0;color:rgba(235,235,245,.6);line-height:1.45}"
                + "h1{margin:0;font-size:22px}button{margin-top:10px;padding:13px 26px;border:0;border-radius:999px;background:#0a84ff;color:#fff;font-size:16px;font-weight:600}"
                + ".dl{background:#1c1c1e;margin-top:22px}"
                + "</style></head><body><h1>Can't reach your NAS</h1><p>Check that Tailscale is on, then try again.</p>"
                + "<div><button onclick=\"location.replace('" + home + "')\">Try again</button></div>"
                + (Downloads.list(this).length() > 0 ? "<div><button class=dl onclick=\"VaultApp.openDownloads()\">Watch your downloads</button></div>" : "")
                + "<p><a style='color:#0a84ff' href='#' onclick=\"VaultApp.connect('')\">Use another address</a></p>"
                // Tried again every few seconds, and when the phone comes back to the app: on once Tailscale or the NAS is.
                + "<script>function t(){fetch('api/me',{cache:'no-store'}).then(function(r){if(r.ok)location.replace('" + home + "')}).catch(function(){})}"
                + "setInterval(function(){if(!document.hidden)t()},4000);document.addEventListener('visibilitychange',t)</script></body></html>";
        web.loadDataWithBaseURL(home, page, "text/html", "utf-8", null);
    }

    private void leaveFullscreen() {
        if (fullscreen == null) return;
        root.removeView(fullscreen);
        fullscreen = null;
        web.setVisibility(View.VISIBLE);
        if (fullscreenDone != null) fullscreenDone.onCustomViewHidden();
        fullscreenDone = null;
    }

    @Override
    protected void onActivityResult(int code, int result, Intent data) {
        super.onActivityResult(code, result, data);
        if (code != PICK_FILES || picking == null) return;
        Uri[] uris = null;
        if (result == RESULT_OK && data != null) {
            if (data.getClipData() != null) {
                uris = new Uri[data.getClipData().getItemCount()];
                for (int i = 0; i < uris.length; i++) uris[i] = data.getClipData().getItemAt(i).getUri();
            } else if (data.getData() != null) {
                uris = new Uri[]{data.getData()};
            }
        }
        picking.onReceiveValue(uris);
        picking = null;
    }

    /** Whether this is a TV (Android TV, Google TV): it gets V-alt's TV screens, driven by the remote. */
    static boolean onTV(android.content.Context c) {
        android.app.UiModeManager ui = (android.app.UiModeManager) c.getSystemService(UI_MODE_SERVICE);
        return (ui != null && ui.getCurrentModeType() == android.content.res.Configuration.UI_MODE_TYPE_TELEVISION)
                || c.getPackageManager().hasSystemFeature(android.content.pm.PackageManager.FEATURE_LEANBACK);
    }

    /** Where V-alt opens: the same everywhere; on a TV the page itself opens on Media. */
    private String startPage() {
        return home;
    }

    /** Whether this device can run 64-bit ARM code; if not, it needs the 32-bit APK. */
    static boolean arm64() {
        for (String abi : android.os.Build.SUPPORTED_ABIS) if (abi.startsWith("arm64") || abi.startsWith("x86_64")) return true;
        return false;
    }

    @Override
    public void onBackPressed() {
        // On a TV, a sheet or menu open in the page closes first, as a tap outside it would.
        if (onTV(this) && web != null && !home.isEmpty()) {
            // The one call that waits for the page's answer: whether it closed something (see callPage).
            web.evaluateJavascript("!!(window.vaultBack && window.vaultBack())", handled -> {
                if (!"true".equals(handled)) backAsBefore();
            });
            return;
        }
        backAsBefore();
    }

    private void backAsBefore() {
        if (fullscreen != null) leaveFullscreen();
        else if (web.canGoBack()) web.goBack();
        else super.onBackPressed();
    }

    @Override
    protected void onSaveInstanceState(Bundle out) {
        super.onSaveInstanceState(out);
        web.saveState(out);
    }

    @Override
    protected void onResume() {
        super.onResume();
        current = new WeakReference<>(this);
        web.onResume();
        Downloads.listen(this);
        changed();
        if (castCtx == null) watchCast(); else tellCast();
        // Back in front: the page checks for a newer version of itself (it can't tell on its own inside the app).
        callPage("Resumed");
        // Back from allowing V-alt to install apps: the update carries on.
        if (updateAsked && Updater.resumeAfterAllow(this)) Updater.install(this, this::updateSaid);
    }

    @Override
    protected void onPause() {
        Downloads.unlisten(this);
        web.onPause();
        super.onPause();
    }

    @Override
    protected void onDestroy() {
        web.destroy();
        super.onDestroy();
    }

    private boolean updateAsked;

    // ---- What's playing on a TV, for the bar above the tabs ----

    private com.google.android.gms.cast.framework.CastContext castCtx;
    private com.google.android.gms.cast.framework.media.RemoteMediaClient castClient;
    private final com.google.android.gms.cast.framework.media.RemoteMediaClient.Callback castState = new com.google.android.gms.cast.framework.media.RemoteMediaClient.Callback() {
        @Override public void onStatusUpdated() { tellCast(); }
        @Override public void onMetadataUpdated() { tellCast(); }
    };
    private final com.google.android.gms.cast.framework.SessionManagerListener<com.google.android.gms.cast.framework.CastSession> castSessions = new com.google.android.gms.cast.framework.SessionManagerListener<com.google.android.gms.cast.framework.CastSession>() {
        @Override public void onSessionStarted(com.google.android.gms.cast.framework.CastSession s, String id) { follow(s); }
        @Override public void onSessionResumed(com.google.android.gms.cast.framework.CastSession s, boolean was) { follow(s); }
        @Override public void onSessionEnded(com.google.android.gms.cast.framework.CastSession s, int e) { follow(null); }
        @Override public void onSessionStarting(com.google.android.gms.cast.framework.CastSession s) { }
        @Override public void onSessionStartFailed(com.google.android.gms.cast.framework.CastSession s, int e) { }
        @Override public void onSessionEnding(com.google.android.gms.cast.framework.CastSession s) { }
        @Override public void onSessionResuming(com.google.android.gms.cast.framework.CastSession s, String id) { }
        @Override public void onSessionResumeFailed(com.google.android.gms.cast.framework.CastSession s, int e) { }
        @Override public void onSessionSuspended(com.google.android.gms.cast.framework.CastSession s, int r) { }
    };

    private void watchCast() {
        try {
            com.google.android.gms.cast.framework.CastContext.getSharedInstance(this, java.util.concurrent.Executors.newSingleThreadExecutor()).addOnSuccessListener(this, c -> {
                castCtx = c;
                c.getSessionManager().addSessionManagerListener(castSessions, com.google.android.gms.cast.framework.CastSession.class);
                follow(c.getSessionManager().getCurrentCastSession());
            });
        } catch (Exception ignored) {
            // No Google Play services: no casting bar.
        }
    }

    private void follow(com.google.android.gms.cast.framework.CastSession s) {
        if (castClient != null) castClient.unregisterCallback(castState);
        castClient = s == null ? null : s.getRemoteMediaClient();
        if (castClient != null) castClient.registerCallback(castState);
        tellCast();
    }

    /** What the TV is playing, for the page: {title, device, playing, poster}, or null. */
    private String castJson() {
        try {
            com.google.android.gms.cast.framework.CastSession s = castCtx == null ? null : castCtx.getSessionManager().getCurrentCastSession();
            com.google.android.gms.cast.MediaInfo mi = castClient == null ? null : castClient.getMediaInfo();
            if (s == null || !s.isConnected() || mi == null || mi.getCustomData() == null || castClient.getPlayerState() == com.google.android.gms.cast.MediaStatus.PLAYER_STATE_IDLE) return "null";
            JSONObject cd = mi.getCustomData(), about = cd.optJSONObject("about"), o = new JSONObject();
            o.put("title", cd.optString("title"));
            o.put("device", s.getCastDevice() != null ? s.getCastDevice().getFriendlyName() : "your TV");
            o.put("playing", castClient.isPlaying() || castClient.isBuffering());
            o.put("poster", about != null ? about.optString("poster", "") : "");
            return o.toString();
        } catch (Exception e) {
            return "null";
        }
    }

    // What the TV is playing, as last read on the main thread: the Cast SDK answers only there, and the page asks
    // (castNow) from the WebView's own thread.
    private volatile String castNow = "null";

    private void tellCast() {
        runOnUiThread(() -> {
            castNow = castJson();
            callPage("Cast", castNow);
        });
    }

    private void updateSaid(String state, int pct) {
        callPage("Update", JSONObject.quote(state), String.valueOf(pct));
    }

    // The page shows what's downloaded and how far the rest have got.
    @Override
    public void changed() {
        callPage("Downloads", Downloads.list(this).toString());
    }

    @Override
    public void onRequestPermissionsResult(int code, String[] perms, int[] results) {
        super.onRequestPermissionsResult(code, perms, results);
        if (code != ASK_NOTICES) return;
        boolean ok = results.length > 0 && results[0] == android.content.pm.PackageManager.PERMISSION_GRANTED;
        NoticeJob.set(this, ok);
        callPage("Notices", ok ? "'on'" : "'blocked'");
    }

    /** Opens a film or series from the player's More like this, on its page in V-alt. */
    void openTitle(JSONObject x) {
        callPage("OpenTitle", x.toString());
    }

    /**
     * Tells the page something: runs window.vault&lt;name&gt;(args) if the page answers it. Each arg is already
     * JavaScript (JSON, or a quoted string). The page's side, and what it can ask of the app (Bridge below), are listed
     * in frontend/web/src/helpers/app.js.
     */
    private void callPage(String name, String... args) {
        String fn = "window.vault" + name;
        String js = fn + " && " + fn + "(" + String.join(", ", args) + ")";
        runOnUiThread(() -> { if (web != null) web.evaluateJavascript(js, null); });
    }

    /** What the page can ask of the app. */
    class Bridge {
        /** From the setup screen: the address typed, or empty to type another. */
        @JavascriptInterface
        public void connect(String text) {
            runOnUiThread(() -> {
                if (text == null || text.isEmpty()) { setup(null); return; }
                String url = serverFrom(text);
                if (url == null) { setup("That doesn't look like a V-alt address."); return; }
                useServer(url);
                web.loadUrl(startPage());
            });
        }

        /** Keeps a film or episode on the phone: {url, subtitleUrl, posterUrl, title, detail, show, season, episode, path}. */
        @JavascriptInterface
        public void download(String json) {
            try {
                JSONObject o = new JSONObject(json);
                if (!ours(o.getString("url"))) return;
                if (!ours(o.optString("subtitleUrl", ""))) o.put("subtitleUrl", "");
                Downloads.add(MainActivity.this, o);
            } catch (Exception e) {
                runOnUiThread(() -> Toast.makeText(MainActivity.this, "That can't be downloaded.", Toast.LENGTH_SHORT).show());
            }
        }

        /** Every download and how far it's got, for the page. */
        @JavascriptInterface
        public String downloads() {
            return Downloads.list(MainActivity.this).toString();
        }

        /** The app's own licences and source: AboutActivity. */
        @JavascriptInterface
        public void about() {
            runOnUiThread(() -> startActivity(new Intent(MainActivity.this, AboutActivity.class)));
        }

        @JavascriptInterface
        public void openDownloads() {
            runOnUiThread(() -> startActivity(new Intent(MainActivity.this, DownloadsActivity.class)));
        }

        /** This device, lent to the NAS: {joined, id, battery, slow, hasBattery}: the battery level below which it starts
         *  nothing, and the speed (Mbit/s) below which a transfer waits. */
        @JavascriptInterface
        public String lending() {
            try {
                return new org.json.JSONObject().put("joined", Lender.joined(MainActivity.this))
                        .put("id", Lender.prefs(MainActivity.this).getString("id", ""))
                        .put("battery", Lender.minBattery(MainActivity.this))
                        .put("slow", Lender.slowMbps(MainActivity.this))
                        .put("hasBattery", Lender.hasBattery(MainActivity.this)).toString();
            } catch (org.json.JSONException e) {
                return "{}";
            }
        }

        @JavascriptInterface
        public void setLendBattery(int pct) {
            Lender.setMinBattery(MainActivity.this, pct);
        }

        /** The speed (Mbit/s, 1 to 1.5) below which fetching or sending a film waits. */
        @JavascriptInterface
        public void setLendSlow(float mbps) {
            Lender.setSlowMbps(MainActivity.this, mbps);
        }

        /** V-alt's notifications as the phone's own: "on", "off" or "blocked". */
        @JavascriptInterface
        public String notices() {
            if (NoticeJob.enabled(MainActivity.this)) return "on";
            // Refused for good: only the phone's settings can allow them now.
            boolean asked = getSharedPreferences("valt", MODE_PRIVATE).getBoolean("noticesAsked", false);
            boolean granted = checkSelfPermission(android.Manifest.permission.POST_NOTIFICATIONS) == android.content.pm.PackageManager.PERMISSION_GRANTED;
            return asked && !granted && !shouldShowRequestPermissionRationale(android.Manifest.permission.POST_NOTIFICATIONS) ? "blocked" : "off";
        }

        @JavascriptInterface
        public void setNotices(boolean on) {
            runOnUiThread(() -> {
                if (!on) { NoticeJob.set(MainActivity.this, false); return; }
                if (checkSelfPermission(android.Manifest.permission.POST_NOTIFICATIONS) == android.content.pm.PackageManager.PERMISSION_GRANTED) {
                    NoticeJob.set(MainActivity.this, true);
                    callPage("Notices", "'on'");
                } else {
                    getSharedPreferences("valt", MODE_PRIVATE).edit().putBoolean("noticesAsked", true).apply();
                    requestPermissions(new String[]{android.Manifest.permission.POST_NOTIFICATIONS}, ASK_NOTICES);
                }
            });
        }

        /** Updates the app from V-alt, in the app; how it goes comes back to the page as window.vaultUpdate(state, pct). */
        @JavascriptInterface
        public void installUpdate(String url) {
            if (!ours(url)) return;
            // A 32-bit device (many TVs) gets the APK made for it.
            String apk = arm64() ? url : url.replace("/vault.apk", "/vault-armv7.apk");
            runOnUiThread(() -> {
                updateAsked = true;
                Updater.start(MainActivity.this, apk, MainActivity.this::updateSaid);
            });
        }

        /** What's playing on a TV, as JSON, or "null". */
        @JavascriptInterface
        public String castNow() { return castNow; }

        @JavascriptInterface
        public void castToggle() { runOnUiThread(() -> { if (castClient != null) castClient.togglePlayback(); }); }

        /** The remote for what the TV is playing. */
        @JavascriptInterface
        public void castOpen() { runOnUiThread(() -> startActivity(new Intent(MainActivity.this, PlayerActivity.class))); }

        /** Whether this is a TV, for the page: its TV screens. */
        @JavascriptInterface
        public boolean tv() { return onTV(MainActivity.this); }

        @JavascriptInterface
        public int version() {
            return BuildConfig.VERSION_CODE;
        }

        /**
         * Plays a film or episode: {url, subtitle, title, detail, path, start, base, queue}; start in seconds; queue is the
         * episodes after it, each {url, subtitle, title, detail, path}.
         */
        @JavascriptInterface
        public void play(String json) {
            try {
                JSONObject o = new JSONObject(json);
                // Only Vault's own files: the page can't make the player fetch from anywhere else.
                if (!ours(o.getString("url"))) return;
                if (!ours(o.optString("subtitle", ""))) o.put("subtitle", "");
                org.json.JSONArray queue = o.optJSONArray("queue"), kept = new org.json.JSONArray();
                if (queue != null) {
                    for (int i = 0; i < queue.length(); i++) {
                        JSONObject q = queue.getJSONObject(i);
                        if (!ours(q.optString("url"))) continue;
                        if (!ours(q.optString("subtitle", ""))) q.put("subtitle", "");
                        kept.put(q);
                    }
                }
                String base = ours(o.optString("base", "")) ? o.getString("base") : home;
                // The language wanted first, as the NAS's owner chose it: kept, for films watched offline too.
                org.json.JSONArray words = o.optJSONArray("langWords");
                if (words != null) getSharedPreferences("valt", MODE_PRIVATE).edit().putString("langWords", words.toString()).apply();
                Intent i = new Intent(MainActivity.this, PlayerActivity.class)
                        .putExtra("item", o.toString())
                        .putExtra("queue", kept.toString())
                        .putExtra("base", base)
                        .putExtra("start", o.optDouble("start", 0));
                runOnUiThread(() -> startActivity(i));
            } catch (Exception e) {
                runOnUiThread(() -> Toast.makeText(MainActivity.this, "That can't be played.", Toast.LENGTH_SHORT).show());
            }
        }

        private boolean ours(String url) {
            if (url == null || url.isEmpty()) return true;
            Uri u = Uri.parse(url);
            return secure(u.getScheme()) && host.equals(u.getHost());
        }
    }
}
