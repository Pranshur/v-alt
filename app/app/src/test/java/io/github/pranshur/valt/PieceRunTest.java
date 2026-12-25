package io.github.pranshur.valt;

import static org.junit.Assert.*;

import java.io.File;
import java.nio.file.Files;
import java.util.ArrayList;
import java.util.List;
import java.util.TreeSet;
import org.json.JSONArray;
import org.json.JSONObject;
import org.junit.Test;

/** Converting in pieces, against a fake NAS: a stop loses only the piece it was on, and the next run carries on. */
public class PieceRunTest {
    /** A NAS with n pieces of 300 s, cut all at once or one more each time it's asked. */
    static final class FakeNas implements Lending.PieceRun.Nas {
        final int n;
        int cut;
        final TreeSet<Integer> back = new TreeSet<>();
        final List<String> did = new ArrayList<>();
        int stopAfterSends = -1, sends;
        boolean stop;

        FakeNas(int n, boolean cutAtOnce) { this.n = n; this.cut = cutAtOnce ? n : 0; }

        @Override public JSONObject pieces() throws Exception {
            if (cut < n) cut++;
            JSONArray list = new JSONArray();
            for (int i = 0; i < cut; i++) list.put(new JSONObject().put("i", i).put("start", i * 300.0).put("end", (i + 1) * 300.0));
            return new JSONObject().put("pieces", list).put("have", new JSONArray(back)).put("cut", cut == n);
        }
        @Override public boolean fetch(int i, File to) throws Exception { did.add("fetch " + i); Files.write(to.toPath(), new byte[]{1}); return true; }
        @Override public String send(int i, File from) {
            did.add("send " + i);
            back.add(i);
            if (++sends == stopAfterSends) stop = true;
            return back.size() == n ? "done" : null;
        }
        @Override public void sleep(long ms) { did.add("wait"); }
        @Override public boolean stopped() { return stop; }
    }

    static final Lending.PieceRun.Encoder COPY = (pc, from, to) -> { Files.write(to.toPath(), new byte[]{2}); return null; };

    private static File dir() throws Exception { return Files.createTempDirectory("pieces").toFile(); }

    @Test public void wholeFilmInOrder() throws Exception {
        FakeNas nas = new FakeNas(3, true);
        assertNull(new Lending.PieceRun(nas, COPY, dir(), s -> { }).run());
        assertEquals(List.of("fetch 0", "send 0", "fetch 1", "send 1", "fetch 2", "send 2"), nas.did);
    }

    @Test public void aStopKeepsWhatsBackAndTheNextRunCarriesOn() throws Exception {
        FakeNas nas = new FakeNas(4, true);
        nas.stopAfterSends = 2;
        File d = dir();
        assertEquals("stopped", new Lending.PieceRun(nas, COPY, d, s -> { }).run());
        assertEquals(new TreeSet<>(List.of(0, 1)), nas.back);
        // Another device (or this one, later) takes it: it starts at piece 2, not at the beginning.
        nas.stop = false;
        nas.did.clear();
        assertNull(new Lending.PieceRun(nas, COPY, d, s -> { }).run());
        assertEquals(List.of("fetch 2", "send 2", "fetch 3", "send 3"), nas.did);
        assertEquals(0, d.listFiles().length); // nothing left behind
    }

    @Test public void startsWhileTheNasIsStillCutting() throws Exception {
        FakeNas nas = new FakeNas(2, false);
        List<Double> bases = new ArrayList<>();
        Lending.PieceRun.Encoder enc = (pc, from, to) -> { bases.add(pc.base); return COPY.convert(pc, from, to); };
        assertNull(new Lending.PieceRun(nas, enc, dir(), s -> { }).run());
        assertEquals(List.of("fetch 0", "send 0", "fetch 1", "send 1"), nas.did);
        assertEquals(0.5, bases.get(1), 1e-9);
    }

    @Test public void aPieceThatCantBeConvertedSaysWhy() throws Exception {
        FakeNas nas = new FakeNas(2, true);
        String why = new Lending.PieceRun(nas, (pc, f, t) -> "no picture made", dir(), s -> { }).run();
        assertEquals("couldn't convert: no picture made", why);
        assertTrue(nas.back.isEmpty());
    }
}
