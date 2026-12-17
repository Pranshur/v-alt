package io.github.pranshur.valt;

import static org.junit.Assert.assertEquals;

import io.github.pranshur.valt.Lending.Go;
import org.junit.Test;

/** The person's rule for converting: on Wi-Fi at 75% or more any time, or plugged in above the floor. */
public class LendingRuleTest {
    private static Go rule(boolean wifi, int level, boolean charging) {
        return Lending.rule(wifi, true, level, charging, 30);
    }

    @Test public void onWifiAt75OrMoreAnyTime() {
        assertEquals(Go.START, rule(true, 89, false)); // in use, unplugged: the S26 Ultra at 89%
        assertEquals(Go.START, rule(true, 75, false));
        assertEquals(Go.START, rule(true, 89, true));
    }

    @Test public void unpluggedBelow75FinishesOnlyTheFilmGoing() {
        assertEquals(Go.FINISH, rule(true, 74, false));
        assertEquals(Go.FINISH, rule(true, 16, false));
        assertEquals(Go.STOP, rule(true, 15, false));
    }

    @Test public void pluggedInFromTheFloor() {
        assertEquals(Go.START, rule(true, 30, true));
        assertEquals(Go.FINISH, rule(true, 29, true));
        assertEquals(Go.START, Lending.rule(true, true, 45, true, 40));
        assertEquals(Go.FINISH, Lending.rule(true, true, 35, true, 40));
    }

    @Test public void neverOffAFreeNetwork() {
        assertEquals(Go.STOP, rule(false, 100, true));
        assertEquals(Go.STOP, Lending.rule(false, false, 100, false, 30));
    }

    @Test public void aTvAlways() {
        assertEquals(Go.START, Lending.rule(true, false, 0, false, 30));
    }
}
