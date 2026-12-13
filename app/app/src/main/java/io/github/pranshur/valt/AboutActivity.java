package io.github.pranshur.valt;

import android.app.Activity;
import android.content.Intent;
import android.net.Uri;
import android.os.Bundle;
import android.webkit.WebResourceRequest;
import android.webkit.WebView;
import android.webkit.WebViewClient;

/** About the app: its licence and source, and the libraries it's built with and theirs (libVLC's LGPL among them).
 *  All of it is inside the app, so it opens without the NAS; links out open in the browser. */
public class AboutActivity extends Activity {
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
