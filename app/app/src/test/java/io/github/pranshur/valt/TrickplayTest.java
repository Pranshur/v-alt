package io.github.pranshur.valt;

import static org.junit.Assert.assertArrayEquals;
import static org.junit.Assert.assertEquals;

import java.io.File;
import java.nio.file.Files;
import org.json.JSONObject;
import org.junit.Test;

/** A film's scrubbing frames, kept beside a downloaded film, read back as they were. */
public class TrickplayTest {
    @Test public void keptCopyReadsBack() throws Exception {
        File dir = Files.createTempDirectory("trick").toFile();
        File sheetsDir = new File(dir, "film");
        // As V-alt says it: two sheets.
        JSONObject meta = new JSONObject().put("sheets", 2).put("interval", 10).put("cols", 5).put("rows", 5).put("w", 160).put("h", 90).put("count", 40);
        byte[][] sheets = {new byte[]{1, 2, 3}, new byte[]{4, 5}};
        new MainActivity.Trickplay(meta, sheets, false).save(sheetsDir);
        MainActivity.Trickplay back = MainActivity.Trickplay.read(sheetsDir);
        assertEquals(40, back.meta.getInt("count"));
        assertArrayEquals(sheets[1], back.sheets[1]);
        assertEquals(2, back.sheets.length);
    }
}
