package io.github.pranshur.valt;

import android.Manifest;
import android.app.Activity;
import android.app.DownloadManager;
import android.app.Notification;
import android.app.NotificationChannel;
import android.app.NotificationManager;
import android.app.PendingIntent;
import android.app.job.JobInfo;
import android.app.job.JobParameters;
import android.app.job.JobScheduler;
import android.app.job.JobService;
import android.content.ActivityNotFoundException;
import android.content.BroadcastReceiver;
import android.content.ComponentName;
import android.content.Context;
import android.content.Intent;
import android.content.SharedPreferences;
import android.content.pm.PackageInstaller;
import android.content.pm.PackageManager;
import android.graphics.Color;
import android.net.Uri;
import android.os.Build;
import android.os.PowerManager;
import android.os.Bundle;
import android.os.Environment;
import android.provider.Settings;
import android.util.Log;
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
import com.google.android.gms.cast.CastMediaControlIntent;
import com.google.android.gms.cast.framework.CastOptions.Builder;
import com.google.android.gms.cast.framework.OptionsProvider;
import com.google.android.gms.cast.framework.SessionProvider;
import com.google.android.gms.cast.framework.media.CastMediaOptions;
import com.google.android.gms.cast.framework.media.NotificationOptions;
import io.github.pranshur.valt.Downloads.DownloadsActivity;
import java.io.ByteArrayOutputStream;
import java.io.File;
import java.io.FileInputStream;
import java.io.FileOutputStream;
import java.io.IOException;
import java.io.InputStream;
import java.io.OutputStream;
import java.lang.ref.WeakReference;
import java.net.HttpURLConnection;
import java.net.URL;
import java.nio.charset.StandardCharsets;
import java.util.List;
import org.json.JSONArray;
import org.json.JSONObject;



/**
 * Vault, as on the web: the NAS's own pages, so every update to them is here at once. What the app adds is the
 * player: films and episodes play in VLC, built in, which plays every kind of file on the phone itself.
 */
public class MainActivity extends Activity implements Downloads.Listener {
    static final String TAG = "valt";
    private static final int PICK_FILES = 1, ASK_NOTICES = 2, ASK_UPLOAD_NOTICE = 3;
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
                    // The notices job is scheduled again while it's on, in case an update renamed what it runs.
                    if (NoticeJob.enabled(MainActivity.this)) NoticeJob.set(MainActivity.this, true);
                    else NoticeJob.keepForInvites(MainActivity.this);
                    new Thread(() -> { NoticeJob.check(MainActivity.this); NoticeJob.invites(MainActivity.this); }).start();
                    if (onTV(MainActivity.this)) tvUpdate();
                    new Thread(() -> {
                        Lending.ensure(MainActivity.this);
                        runOnUiThread(() -> { if (!isFinishing()) Lending.askToRun(MainActivity.this); });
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

        String preset = VaultApi.base(this);
        String linked = linkedServer(getIntent());
        if (preset != null && !preset.isEmpty()) useServer(preset);
        // A link to another V-alt than this one: asked first (any web page can open such a link).
        if (linked != null && !linked.equals(home)) {
            if (home.isEmpty()) useServer(linked);
            else if (saved == null) askSwitch(linked); // not again when Android rebuilds the screen
        }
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
            if (home.isEmpty() || linked.equals(home)) {
                useServer(linked);
                web.loadUrl(startPage());
            } else {
                askSwitch(linked);
            }
        } else if (i.getData() != null && secure(i.getData().getScheme()) && host.equals(i.getData().getHost())) {
            web.loadUrl(i.getData().toString()); // a notification's page
        }
    }

    /** A valt://connect link to a V-alt other than this one's: switching only if they say so, as any website or
     *  message can open such a link and a page there would get the app's bridge. */
    private void askSwitch(String url) {
        String to = Uri.parse(url).getHost(), from = host;
        Log.i(TAG, "[connect] a link to " + to + " (this app uses " + from + "): asking");
        new android.app.AlertDialog.Builder(this, R.style.Vault_Dialog)
                .setTitle("Switch V-alt?")
                .setMessage("A link wants this app to use " + to + " instead of " + from + ".\n\nSwitch only if it's a V-alt you trust.")
                .setPositiveButton("Switch", (d, w) -> {
                    Log.i(TAG, "[connect] switched to " + to);
                    useServer(url);
                    web.loadUrl(startPage());
                })
                .setNegativeButton("Stay", (d, w) -> Log.i(TAG, "[connect] stayed on " + from))
                .show();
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
        inFront = true;
        // A TV update downloaded while a film played is installed now, back on V-alt's screens.
        if (tvUpdateReady) { tvUpdateReady = false; tvInstall(); }
    }

    @Override
    protected void onPause() {
        inFront = false;
        Downloads.unlisten(this);
        web.onPause();
        super.onPause();
    }

    @Override
    protected void onDestroy() {
        Downloads.NasWork.pageGone();
        web.destroy();
        super.onDestroy();
    }

    private boolean updateAsked;

    // ---- A TV updates itself ----
    // TVs have no update banner and fetching the app by hand on a remote is painful: when V-alt opens on a TV and the
    // NAS has a newer app, it's downloaded at once and installed (Android asks to confirm with one OK on TVs older than
    // Android 12; the very first time, it asks for V-alt to be allowed to install apps). Never during a film: it waits
    // until V-alt's own screens are back in front.
    private boolean inFront, tvUpdateReady;
    private static volatile boolean tvChecked;

    private void tvUpdate() {
        if (tvChecked) return;
        tvChecked = true;
        String base = home.endsWith("/") ? home : home + "/";
        new Thread(() -> {
            try {
                JSONObject a = new JSONObject(VaultApi.get(base + "api/app", 5000, 8000));
                int v = a.optInt("version");
                if (v <= BuildConfig.VERSION_CODE) { Log.i(TAG, "[update] TV is up to date (" + BuildConfig.VERSION_CODE + ")"); return; }
                Log.i(TAG, "[update] TV: " + BuildConfig.VERSION_CODE + " -> " + v + ", downloading");
                runOnUiThread(() -> Toast.makeText(this, "Updating V-alt to " + a.optString("name", "the new version") + "…", Toast.LENGTH_LONG).show());
                Updater.download(base + (arm64() ? "app/vault.apk" : "app/vault-armv7.apk"), Updater.file(this), (st, pct) -> { });
                runOnUiThread(() -> { if (inFront) tvInstall(); else tvUpdateReady = true; });
            } catch (Exception e) {
                Log.w(TAG, "[update] TV check failed: " + e);
                tvChecked = false; // tried again next time V-alt opens
            }
        }, "valt-tv-update").start();
    }

    private void tvInstall() {
        updateAsked = true;
        Updater.install(this, (st, pct) -> {
            if (st.equals("allow")) Toast.makeText(this, "Allow V-alt to install apps, then come back: it updates itself.", Toast.LENGTH_LONG).show();
            else if (st.equals("failed")) Toast.makeText(this, "V-alt couldn't update. It tries again next time.", Toast.LENGTH_LONG).show();
        });
    }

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

    // Uploads going: the page's renderer stays important with the app out of sight (by default Android may freeze it
    // then, and OnePlus and similar phones soon do), and the first time, the phone is asked to show the upload
    // notification (it's hidden without that) and to let V-alt run in the background (otherwise such phones stop it).
    private volatile boolean uploading;

    private void uploading(boolean on) {
        uploading = on;
        Log.i(TAG, "[uploads] " + (on ? "going: renderer kept important" : "done"));
        if (Build.VERSION.SDK_INT >= 26) web.setRendererPriorityPolicy(WebView.RENDERER_PRIORITY_IMPORTANT, !on);
        if (!on) return;
        SharedPreferences p = getSharedPreferences("valt", MODE_PRIVATE);
        if (Build.VERSION.SDK_INT >= 33 && checkSelfPermission(android.Manifest.permission.POST_NOTIFICATIONS) != android.content.pm.PackageManager.PERMISSION_GRANTED
                && !p.getBoolean("uploadNoticeAsked", false)) {
            p.edit().putBoolean("uploadNoticeAsked", true).apply();
            Log.i(TAG, "[uploads] asking to show the upload notification");
            requestPermissions(new String[]{android.Manifest.permission.POST_NOTIFICATIONS}, ASK_UPLOAD_NOTICE);
            return; // the background ask follows the answer
        }
        askToRunForUploads();
    }

    // Asked at most once a week while V-alt is held back to save battery.
    private void askToRunForUploads() {
        if (getSystemService(PowerManager.class).isIgnoringBatteryOptimizations(getPackageName())) return;
        SharedPreferences p = getSharedPreferences("valt", MODE_PRIVATE);
        if (System.currentTimeMillis() - p.getLong("uploadRunAsked", 0) < 7 * 86_400_000L) return;
        p.edit().putLong("uploadRunAsked", System.currentTimeMillis()).apply();
        Log.i(TAG, "[uploads] asking to run in the background");
        try {
            startActivity(new Intent(Settings.ACTION_REQUEST_IGNORE_BATTERY_OPTIMIZATIONS, Uri.parse("package:" + getPackageName())));
        } catch (Exception noScreen) {
            Log.i(TAG, "[uploads] no battery screen: " + noScreen);
        }
    }

    @Override
    public void onRequestPermissionsResult(int code, String[] perms, int[] results) {
        super.onRequestPermissionsResult(code, perms, results);
        if (code == ASK_UPLOAD_NOTICE) { askToRunForUploads(); return; }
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
                if (url == null) { Log.w(TAG, "[connect] not a V-alt address"); setup("That doesn't look like a V-alt address."); return; }
                Log.i(TAG, "[connect] " + url);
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
                Log.w(TAG, "[download] refused: " + e);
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
                return new org.json.JSONObject().put("joined", Lending.joined(MainActivity.this))
                        .put("id", Lending.prefs(MainActivity.this).getString("id", ""))
                        .put("battery", Lending.minBattery(MainActivity.this))
                        .put("slow", Lending.slowMbps(MainActivity.this))
                        .put("hasBattery", Lending.hasBattery(MainActivity.this)).toString();
            } catch (org.json.JSONException e) {
                return "{}";
            }
        }

        @JavascriptInterface
        public void setLendBattery(int pct) {
            Log.i(TAG, "[lending] lowest battery " + pct + "%");
            Lending.setMinBattery(MainActivity.this, pct);
        }

        /** The speed (Mbit/s, 1 to 1.5) below which fetching or sending a film waits. */
        @JavascriptInterface
        public void setLendSlow(float mbps) {
            Log.i(TAG, "[lending] slowest network " + mbps + " Mbit/s");
            Lending.setSlowMbps(MainActivity.this, mbps);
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
            Log.i(TAG, "[notices] turned " + (on ? "on" : "off"));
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
            Log.i(TAG, "[update] fetching " + apk);
            runOnUiThread(() -> {
                updateAsked = true;
                Updater.start(MainActivity.this, apk, MainActivity.this::updateSaid);
            });
        }

        /** What's playing on a TV, as JSON, or "null". */
        /** The page's uploads, as they go: shown in the "NAS working" notification, which keeps them going. */
        @JavascriptInterface
        public void uploads(String json) {
            Downloads.NasWork.uploads(MainActivity.this, json);
            boolean active = json.contains("\"active\":true");
            if (active != uploading) runOnUiThread(() -> uploading(active));
        }

        /** Films are downloading to the NAS: the notification follows them until they're in. */
        @JavascriptInterface
        public void nasDownloading() { if (!onTV(MainActivity.this)) Downloads.NasWork.nasDownloading(MainActivity.this); }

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

    /** About the app: its licence and source, and the libraries it's built with and theirs (libVLC's LGPL among them).
     *  All of it is inside the app, so it opens without the NAS; links out open in the browser. */
    public static class AboutActivity extends Activity {
        private WebView web;

        @Override
        protected void onCreate(Bundle saved) {
            super.onCreate(saved);
            web = new WebView(this);
            web.setBackgroundColor(0xFF000000);
            web.getSettings().setJavaScriptEnabled(false);
            web.getSettings().setAllowFileAccess(false); // the app's own assets are still readable; nothing else is
            web.setWebViewClient(new WebViewClient() {
                @Override
                public boolean shouldOverrideUrlLoading(WebView v, WebResourceRequest r) {
                    Uri u = r.getUrl();
                    String p = u.getPath();
                    if ("file".equals(u.getScheme()) && p != null && p.startsWith("/android_asset/")) {
                        if (p.endsWith(".txt")) showText(p.substring("/android_asset/".length()));
                        return true;
                    }
                    try {
                        startActivity(new Intent(Intent.ACTION_VIEW, u));
                    } catch (Exception ignored) {
                    }
                    return true;
                }
            });
            setContentView(web);
            web.loadUrl("file:///android_asset/about.html");
        }

        // A licence's full text, white on black like the rest; Back returns to the list.
        private void showText(String asset) {
            String text;
            try (java.io.InputStream in = getAssets().open(asset)) {
                text = new String(IO.readAll(in), java.nio.charset.StandardCharsets.UTF_8);
            } catch (java.io.IOException e) {
                return;
            }
            String safe = text.replace("&", "&amp;").replace("<", "&lt;").replace(">", "&gt;");
            web.loadDataWithBaseURL("file:///android_asset/", "<!doctype html><meta name=viewport content='width=device-width'>"
                    + "<body style='margin:0;padding:16px;background:#000;color:#e5e5ea'><pre style='white-space:pre-wrap;"
                    + "font:12px/1.45 monospace'>" + safe + "</pre>", "text/html", "utf-8", null);
            reading = true;
        }

        private boolean reading;

        @Override
        public void onBackPressed() {
            if (reading) {
                reading = false;
                web.loadUrl("file:///android_asset/about.html");
            } else {
                super.onBackPressed();
            }
        }
    }

    /**
     * Casting the way Chromecast devices and Google TVs mean it: the TV is given the film's address on V-alt and plays it
     * itself, so the phone is only a remote. Closing the app, or the phone's screen going off, leaves the film playing;
     * its controls stay in the notifications and on the lock screen.
     */
    public static class CastOptions implements OptionsProvider {
        @Override
        public com.google.android.gms.cast.framework.CastOptions getCastOptions(Context c) {
            NotificationOptions note = new NotificationOptions.Builder()
                    .setTargetActivityClassName(PlayerActivity.class.getName())
                    .build();
            return new Builder()
                    .setReceiverApplicationId(CastMediaControlIntent.DEFAULT_MEDIA_RECEIVER_APPLICATION_ID)
                    .setCastMediaOptions(new CastMediaOptions.Builder().setNotificationOptions(note).setExpandedControllerActivityClassName(PlayerActivity.class.getName()).build())
                    .setStopReceiverApplicationWhenEndingSession(true)
                    .build();
        }

        @Override
        public List<SessionProvider> getAdditionalSessionProviders(Context c) { return null; }
    }

    /**
     * Updates the app from the NAS, inside the app: the new version is downloaded, then handed to Android's installer.
     * Android asks once for V-alt to be allowed to install apps, and confirms the first update; from then on (Android 12
     * and newer) V-alt updates itself with no questions, as it's the one that installed itself.
     */
    public static final class Updater {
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
                    Log.w(TAG, "[update] download failed: " + e);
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
                Log.w(TAG, "[update] install couldn't start: " + e);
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
                Log.i(TAG, "[update] Android says " + status + " " + i.getStringExtra(PackageInstaller.EXTRA_STATUS_MESSAGE));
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

    /** The app's way of asking V-alt something: every request to the NAS goes through here, each with its own time
     *  limits, V-alt's headers on anything that changes something (as its own pages send them), and the connection
     *  always closed afterwards. Call it off the main thread. */
    /**
     * A film's scrubbing frames: V-alt's sheets of small frames and how they're laid out. The one place that knows
     * where V-alt serves them and how a copy is kept beside a downloaded film (meta.json, s1.jpg, s2.jpg...): the
     * player reads them from either, and downloads keep them.
     */
    static final class Trickplay {
        final JSONObject meta;
        final byte[][] sheets;
        final boolean working; // not made yet, being made: ask again in a while

        Trickplay(JSONObject meta, byte[][] sheets, boolean working) { this.meta = meta; this.sheets = sheets; this.working = working; }

        /** From V-alt; sheets null when there are none (yet: working). */
        static Trickplay fetch(String base, String path) throws Exception {
            String q = java.net.URLEncoder.encode(path, "UTF-8");
            JSONObject o = new JSONObject(VaultApi.get(base + "api/media/trickplay?path=" + q, 6000, 20000));
            if (!o.optBoolean("ready")) return new Trickplay(null, null, o.optBoolean("working"));
            JSONObject meta = o.getJSONObject("meta");
            byte[][] data = new byte[meta.getInt("sheets")][];
            for (int k = 0; k < data.length; k++) data[k] = VaultApi.getBytes(base + "api/media/trickplay/sheet?n=" + (k + 1) + "&path=" + q, 6000, 20000);
            return new Trickplay(meta, data, false);
        }

        /** The copy kept in dir. */
        static Trickplay read(java.io.File dir) throws Exception {
            JSONObject meta = new JSONObject(new String(java.nio.file.Files.readAllBytes(new java.io.File(dir, "meta.json").toPath()), StandardCharsets.UTF_8));
            byte[][] data = new byte[meta.getInt("sheets")][];
            for (int k = 0; k < data.length; k++) data[k] = java.nio.file.Files.readAllBytes(new java.io.File(dir, "s" + (k + 1) + ".jpg").toPath());
            return new Trickplay(meta, data, false);
        }

        /** Keeps a copy in dir, to read offline. */
        void save(java.io.File dir) throws Exception {
            //noinspection ResultOfMethodCallIgnored
            dir.mkdirs();
            for (int k = 0; k < sheets.length; k++) java.nio.file.Files.write(new java.io.File(dir, "s" + (k + 1) + ".jpg").toPath(), sheets[k]);
            java.nio.file.Files.write(new java.io.File(dir, "meta.json").toPath(), meta.toString().getBytes(StandardCharsets.UTF_8));
        }
    }

    public static final class VaultApi {
        /** Where V-alt is (its address over the tailnet), as this device was set up: the one place it's kept. */
        static String base(Context c) {
            return c.getSharedPreferences("valt", Context.MODE_PRIVATE).getString("server", BuildConfig.VAULT_URL);
        }

        private VaultApi() { }

        /** V-alt's answer to a change: its status and what it said (its error, when it refused). */
        static final class Answer {
            final int code;
            final String body;

            Answer(int code, String body) { this.code = code; this.body = body; }

            boolean ok() { return code >= 200 && code < 300; }

            /** What V-alt said when it refused, or otherwise when it said nothing readable. */
            String why(String otherwise) {
                try {
                    String e = new org.json.JSONObject(body).optString("error");
                    return e.isEmpty() ? otherwise : e;
                } catch (Exception ex) {
                    return otherwise;
                }
            }
        }

        /** V-alt answered, and said no (anything but 200): unlike the NAS being away, asking again won't change it. */
        static final class Refused extends IOException {
            final int code;

            Refused(int code) { super("HTTP " + code); this.code = code; }
        }

        /** One look at a job on the NAS: null while it's still going, else how it ended. */
        interface Step<T> { T ask() throws Exception; }

        /** Waits on a job on the NAS by V-alt's own pages' rules: asks every everyMs until step answers, and returns that.
         *  While the NAS can't be reached it keeps asking; anything else going wrong (V-alt refusing, say) ends it. After
         *  withinMs it gives up with a TimeoutException, so nothing waits for ever; once stop says so, with an
         *  InterruptedException. Call it off the main thread. */
        static <T> T waitFor(Step<T> step, long everyMs, long withinMs, java.util.function.BooleanSupplier stop) throws Exception {
            for (long asked = 0; ; asked += everyMs) {
                if (asked >= withinMs) throw new java.util.concurrent.TimeoutException("Taking too long.");
                Thread.sleep(everyMs);
                if (stop.getAsBoolean()) throw new InterruptedException();
                try {
                    T done = step.ask();
                    if (done != null) return done;
                } catch (Refused r) {
                    throw r;
                } catch (IOException away) {
                    // The NAS is away for now (Wi-Fi changing, a restart): asked again next time.
                }
            }
        }

        /** Reads url; anything but 200 is an IOException. */
        static byte[] getBytes(String url, int connectMs, int readMs) throws IOException {
            HttpURLConnection c = open(url, connectMs, readMs);
            try {
                if (c.getResponseCode() != 200) throw new Refused(c.getResponseCode());
                try (InputStream in = c.getInputStream()) { return IO.readAll(in); }
            } finally {
                c.disconnect();
            }
        }

        static String get(String url, int connectMs, int readMs) throws IOException {
            return new String(getBytes(url, connectMs, readMs), StandardCharsets.UTF_8);
        }

        /** POSTs json to url, with the headers V-alt asks of a change. */
        static Answer post(String url, String json, int connectMs, int readMs) throws IOException {
            URL u = new URL(url);
            HttpURLConnection h = open(url, connectMs, readMs);
            try {
                h.setRequestMethod("POST");
                h.setDoOutput(true);
                h.setRequestProperty("Content-Type", "application/json");
                h.setRequestProperty("X-Vault", "1");
                h.setRequestProperty("Origin", u.getProtocol() + "://" + u.getAuthority());
                try (OutputStream out = h.getOutputStream()) { out.write(json.getBytes(StandardCharsets.UTF_8)); }
                int code = h.getResponseCode();
                InputStream in = code < 400 ? h.getInputStream() : h.getErrorStream();
                String body = "";
                if (in != null) try (InputStream i = in) { body = new String(IO.readAll(i), StandardCharsets.UTF_8); }
                return new Answer(code, body);
            } finally {
                h.disconnect();
            }
        }

        /** A POST to base + path that's done with once sent, for syncing in the background: whether V-alt took it. A
         *  refusal that will never change (the film is gone, say) counts as taken, so it isn't sent again and again. Not for
         *  anything someone is waiting on: they're told what V-alt said (post, Answer.why). */
        static boolean postTaken(String base, String path, String json) {
            if (base == null || base.isEmpty()) return false;
            try {
                int code = post(base + path, json, 8000, 15000).code;
                return code >= 200 && code < 300 || code == 400 || code == 404;
            } catch (IOException e) {
                return false;
            }
        }

        /** A connection to read as it comes (a download): the caller reads it and disconnects it. */
        static HttpURLConnection open(String url, int connectMs, int readMs) throws IOException {
            HttpURLConnection c = (HttpURLConnection) new URL(url).openConnection();
            c.setConnectTimeout(connectMs);
            c.setReadTimeout(readMs);
            return c;
        }
    }

    /**
     * V-alt's notifications, as Android ones: the web app's push doesn't reach inside the app, so the app asks V-alt
     * for anything new every quarter of an hour (as often as Android lets an app look in the background) and whenever
     * it's opened, and shows what's new: a download finished, the drive needs a look.
     */
    public static class NoticeJob extends JobService {
        private static final int JOB = 11;
        private static final String CHANNEL = "notices", CHANNEL_ALERTS = "alerts", CHANNEL_PARTY = "party";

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
                invites(this);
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
            String base = VaultApi.base(c);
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
                    Log.i(TAG, "[notices] shown: " + n.optString("title"));
                }
                p.edit().putLong("noticeSeen", newest).apply();
            } catch (Exception e) {
                // Not reachable now (Tailscale off): asked again next time.
                Log.i(TAG, "[notices] V-alt not reachable: " + e);
            }
        }

        /** The background check runs for invites to watch together too, even with V-alt's other notifications off. */
        static void keepForInvites(Context c) {
            if (c.checkSelfPermission(Manifest.permission.POST_NOTIFICATIONS) != PackageManager.PERMISSION_GRANTED) return;
            JobScheduler js = c.getSystemService(JobScheduler.class);
            if (js.getPendingJob(JOB) != null) return;
            js.schedule(new JobInfo.Builder(JOB, new ComponentName(c, NoticeJob.class))
                    .setRequiredNetworkType(JobInfo.NETWORK_TYPE_ANY)
                    .setPeriodic(15 * 60 * 1000L)
                    .setPersisted(true)
                    .build());
            Log.i(TAG, "[party] background check for invites on");
        }

        /** An invite to watch together, shown once: tapping it opens V-alt, where Join is. */
        static void invites(Context c) {
            if (c.checkSelfPermission(Manifest.permission.POST_NOTIFICATIONS) != PackageManager.PERMISSION_GRANTED) return;
            String base = VaultApi.base(c);
            if (base == null || base.isEmpty()) return;
            try {
                JSONObject inv = new JSONObject(VaultApi.get(base + "api/party", 8000, 15000)).optJSONObject("invite");
                SharedPreferences p = c.getSharedPreferences("valt", MODE_PRIVATE);
                if (inv == null || inv.optString("id").equals(p.getString("partySeen", ""))) return;
                p.edit().putString("partySeen", inv.optString("id")).apply();
                NotificationManager nm = c.getSystemService(NotificationManager.class);
                channels(nm);
                Intent open = new Intent(c, MainActivity.class).setAction(Intent.ACTION_VIEW).setData(Uri.parse(base));
                nm.notify(inv.optString("id").hashCode(), new Notification.Builder(c, CHANNEL_PARTY)
                        .setSmallIcon(R.drawable.ic_bell)
                        .setContentTitle(inv.optString("by") + " invites you")
                        .setContentText("Watch " + inv.optString("title") + " together")
                        .setAutoCancel(true)
                        .setTimeoutAfter(10 * 60 * 1000L)
                        .setContentIntent(PendingIntent.getActivity(c, inv.optString("id").hashCode(), open, PendingIntent.FLAG_IMMUTABLE))
                        .build());
                Log.i(TAG, "[party] invite shown");
            } catch (Exception e) {
                Log.i(TAG, "[party] not reachable: " + e);
            }
        }

        private static void channels(NotificationManager nm) {
            nm.createNotificationChannel(new NotificationChannel(CHANNEL_PARTY, "Watch together", NotificationManager.IMPORTANCE_HIGH));
            nm.createNotificationChannel(new NotificationChannel(CHANNEL, "Updates", NotificationManager.IMPORTANCE_DEFAULT));
            nm.createNotificationChannel(new NotificationChannel(CHANNEL_ALERTS, "NAS alerts", NotificationManager.IMPORTANCE_HIGH));
        }
    }

    /** Reading and copying streams the way every Android from 8 on can (InputStream's own readAllBytes and transferTo
     *  only exist from Android 13, and crash older phones and most TVs). */
    public static final class IO {
        private IO() { }

        static byte[] readAll(InputStream in) throws IOException {
            ByteArrayOutputStream out = new ByteArrayOutputStream();
            copy(in, out);
            return out.toByteArray();
        }

        static long copy(InputStream in, OutputStream out) throws IOException {
            byte[] buf = new byte[64 * 1024];
            long total = 0;
            int n;
            while ((n = in.read(buf)) > 0) {
                out.write(buf, 0, n);
                total += n;
            }
            return total;
        }
    }
}
