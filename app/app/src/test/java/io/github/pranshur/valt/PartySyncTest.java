package io.github.pranshur.valt;

import static org.junit.Assert.*;

import io.github.pranshur.valt.PlayerActivity.PartySync;
import org.junit.Test;

/** How a TV follows its party: loading first, the countdown, keeping in step without jumping about. */
public class PartySyncTest {
    private static PartySync.In in(String state) {
        PartySync.In i = new PartySync.In();
        i.state = state;
        i.started = true;
        i.now = 100_000;
        i.serverNow = 100_000;
        return i;
    }

    @Test public void loadingPlaysSilentlyUntilThePictureMoves() {
        PartySync.In i = in("loading");
        i.pos = 60_000;
        i.time = 60_000;
        PartySync.Out o = PartySync.decide(i);
        assertTrue(o.play);
        assertEquals(0, o.volume);
        assertNull(o.tell);
        i.playing = true;
        i.muted = true;
        i.time = 60_400;
        o = PartySync.decide(i);
        assertTrue(o.pause && o.moved);
        assertNull("not ready until enough is loaded ahead", o.tell);
    }

    @Test public void readyOnlyOnceEnoughIsLoadedAhead() {
        PartySync.In i = in("loading");
        i.moved = true;
        i.muted = true;
        i.loadingSince = 95_000;
        i.ahead = 2;
        assertNull(PartySync.decide(i).tell);
        i.ahead = 6.5;
        assertEquals("loaded", PartySync.decide(i).tell);
    }

    @Test public void aSlowTvSaysReadyAfterTwentySecondsAnyway() {
        PartySync.In i = in("loading");
        i.moved = true;
        i.ahead = 1;
        i.loadingSince = 100_000 - PartySync.LOAD_MOST - 1;
        assertEquals("loaded", PartySync.decide(i).tell);
    }

    @Test public void countdownPausesAndPutsEveryoneAtTheStart() {
        PartySync.In i = in("playing");
        i.at = 102_500;
        i.pos = 60_000;
        i.time = 70_000;
        i.muted = true;
        PartySync.Out o = PartySync.decide(i);
        assertEquals("3", o.text);
        assertTrue(o.big && o.pause);
        assertEquals(60_000, o.seekTo);
        assertEquals(100, o.volume);
    }

    @Test public void catchesUpOnlyWhenWellOffAndNotTooOften() {
        PartySync.In i = in("playing");
        i.at = 90_000;
        i.pos = 60_000; // the party is at 70 s now
        i.time = 68_000;
        assertEquals("2 s off: no jump", -1, PartySync.decide(i).seekTo);
        i.time = 65_000;
        PartySync.Out o = PartySync.decide(i);
        assertEquals("5 s off: a jump a little ahead", 71_500, o.seekTo);
        assertTrue(o.caught);
        i.lastCatch = 95_000;
        assertEquals("not again within 15 s", -1, PartySync.decide(i).seekTo);
        i.lastCatch = 0;
        i.loading = true;
        assertEquals("not while loading", -1, PartySync.decide(i).seekTo);
    }

    @Test public void pausedHoldsWhereThePartyIs() {
        PartySync.In i = in("paused");
        i.pos = 30_000;
        i.time = 33_000;
        i.playing = true;
        PartySync.Out o = PartySync.decide(i);
        assertTrue(o.pause);
        assertEquals(30_000, o.seekTo);
        assertFalse(o.play);
    }

    @Test public void waitingSaysForWhomAndHowFar() {
        PartySync.In i = in("paused");
        i.waitName = "Ana";
        i.waitAhead = 4.6;
        assertEquals("Waiting for Ana…\nLoading · 4 of 6 s", PartySync.decide(i).text);
        i.waitMe = true;
        assertEquals("Catching up…\nLoading · 4 of 6 s", PartySync.decide(i).text);
        i.waitName = null;
        assertNull("paused by someone: nothing over the film", PartySync.decide(i).text);
    }
}
