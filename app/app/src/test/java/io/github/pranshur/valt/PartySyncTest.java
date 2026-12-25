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
        i.did = "started";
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
        assertEquals("but a touch faster", PartySync.FAST, PartySync.decide(i).rate, 0);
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

    @Test public void startWithoutShowsAfterTwentySecondsOrAtOnceWhenSomeoneCouldNotOpenIt() {
        PartySync.In i = in("loading");
        i.newParty = true;
        i.loaded = true;
        i.slowNames = "Ana";
        i.loadAt = 90_000;
        PartySync.Out o = PartySync.decide(i);
        assertTrue(o.board);
        assertNull("10 s in: not yet", o.button);
        i.loadAt = 100_000 - PartySync.START_WITHOUT;
        o = PartySync.decide(i);
        assertEquals("Start without Ana", o.button);
        assertEquals("startwithout", o.act);
        i.loadAt = 99_000;
        i.someoneFailed = true;
        assertEquals("Start without Ana", PartySync.decide(i).button);
        i.slowNames = "";
        assertNull("nobody slow: no button", PartySync.decide(i).button);
    }

    @Test public void aDeviceThatCouldNotOpenTheFilmSaysSoWithTryAgain() {
        PartySync.In i = in("loading");
        i.newParty = true;
        i.failed = true;
        PartySync.Out o = PartySync.decide(i);
        assertEquals("Couldn't open the film", o.text);
        assertEquals("loading", o.act);
    }

    @Test public void aNewPartyWaitsForEnoughLoadedNotTwentySeconds() {
        PartySync.In i = in("loading");
        i.newParty = true;
        i.moved = true;
        i.ahead = 1;
        i.loadingSince = 0;
        assertNull(PartySync.decide(i).tell);
    }

    @Test public void smallDriftIsFixedBySpeedNotJumps() {
        PartySync.In i = in("playing");
        i.at = 90_000;
        i.pos = 60_000; // the party is at 70 s now
        i.time = 70_500;
        PartySync.Out o = PartySync.decide(i);
        assertEquals("half a second ahead: slower", PartySync.SLOW, o.rate, 0);
        assertEquals(-1, o.seekTo);
        i.time = 69_500;
        assertEquals("behind: faster", PartySync.FAST, PartySync.decide(i).rate, 0);
        i.rate = PartySync.FAST;
        i.time = 69_900;
        assertTrue("still catching up: as it is", Float.isNaN(PartySync.decide(i).rate));
        i.time = 69_950;
        assertEquals("in step: back to normal", 1f, PartySync.decide(i).rate, 0);
        i.time = 70_100;
        assertEquals("overshot: back to normal", 1f, PartySync.decide(i).rate, 0);
        i.rate = 1f;
        i.time = 70_050;
        assertTrue("close enough: nothing", Float.isNaN(PartySync.decide(i).rate));
        i.rate = PartySync.SLOW;
        i.loading = true;
        assertEquals("loading: normal speed", 1f, PartySync.decide(i).rate, 0);
    }

    @Test public void watchingBehindPlaysAtItsOwnPaceWithCatchUp() {
        PartySync.In i = in("playing");
        i.at = 90_000;
        i.pos = 60_000;
        i.time = 30_000;
        i.behind = true;
        PartySync.Out o = PartySync.decide(i);
        assertEquals(-1, o.seekTo);
        assertTrue(o.play);
        assertEquals("Catch up", o.button);
        assertEquals("catchup", o.act);
    }

    @Test public void joiningLateOpensWherethePartyIsNow() {
        PartySync.In i = in("playing");
        i.started = false;
        i.late = true;
        i.at = 90_000;
        i.pos = 60_000;
        PartySync.Out o = PartySync.decide(i);
        assertEquals(70.0, o.startAt, 0.001);
        assertTrue(o.text.startsWith("Catching up with the party"));
    }

    @Test public void playHoldsAMomentWithoutACountdown() {
        PartySync.In i = in("playing");
        i.did = "played";
        i.at = 100_600;
        i.pos = 60_000;
        i.time = 60_000;
        PartySync.Out o = PartySync.decide(i);
        assertNull(o.text);
        assertTrue(o.pause);
        assertTrue(o.next <= 600);
    }

    @Test public void pausedSaysWhyWhenItWasntSomeone() {
        PartySync.In i = in("paused");
        i.pos = 2_832_000;
        i.lost = "drive";
        assertEquals("Paused at 47:12\nThe NAS lost its drive · checking every 10 s", PartySync.decide(i).text);
        i.lost = "";
        i.did = "drive back";
        assertEquals("Paused at 47:12\nDrive back · press play for everyone", PartySync.decide(i).text);
        i.did = "restarted";
        assertEquals("Paused at 47:12\nV-alt restarted · press play for everyone", PartySync.decide(i).text);
    }

    @Test public void theLogInWords() {
        assertEquals("Ana went back 10 s", PartySync.line("skipped", "Ana", "-10", false));
        assertEquals("You skipped 1:30", PartySync.line("skipped", "Ana", "90", true));
        assertEquals("Waited 9 s for Ana", PartySync.line("waited", "Ana", "9", false));
        assertEquals("Ana dropped · can rejoin", PartySync.line("dropped", "Ana", "", false));
        assertEquals("Ana pressed pause too", PartySync.line("too late", "Ana", "pause", false));
        assertTrue(PartySync.flashes("dropped"));
        assertFalse(PartySync.flashes("waiting"));
    }
}
