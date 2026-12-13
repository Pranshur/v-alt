package io.github.pranshur.valt;

import android.content.Context;

import com.google.android.gms.cast.CastMediaControlIntent;
import com.google.android.gms.cast.framework.CastOptions.Builder;
import com.google.android.gms.cast.framework.OptionsProvider;
import com.google.android.gms.cast.framework.SessionProvider;
import com.google.android.gms.cast.framework.media.CastMediaOptions;
import com.google.android.gms.cast.framework.media.NotificationOptions;

import java.util.List;

/**
 * Casting the way Chromecast devices and Google TVs mean it: the TV is given the film's address on V-alt and plays it
 * itself, so the phone is only a remote. Closing the app, or the phone's screen going off, leaves the film playing;
 * its controls stay in the notifications and on the lock screen.
 */
public class CastOptions implements OptionsProvider {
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
