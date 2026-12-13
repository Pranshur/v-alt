package io.github.pranshur.valt;

import java.io.IOException;
import java.io.InputStream;
import java.io.OutputStream;
import java.net.HttpURLConnection;
import java.net.URL;
import java.nio.charset.StandardCharsets;

/** The app's way of asking V-alt something: every request to the NAS goes through here, each with its own time
 *  limits, V-alt's headers on anything that changes something (as its own pages send them), and the connection
 *  always closed afterwards. Call it off the main thread. */
final class VaultApi {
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
