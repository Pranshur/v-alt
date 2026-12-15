package io.github.pranshur.valt;

import android.app.job.JobParameters;
import android.app.job.JobService;
import android.content.Intent;

/** Android's sign that the phone is charging, idle and on an unmetered network: the conversion starts (as a service
 *  of its own, since a film takes longer than Android gives a job). */
public class HelperJob extends JobService {
    @Override
    public boolean onStartJob(JobParameters params) {
        if (Lender.joined(this) && !HelperService.running) {
            try {
                startForegroundService(new Intent(this, HelperService.class));
            } catch (Exception notAllowed) {
                // Android held it back (the app isn't allowed to start in the background): next time.
            }
        }
        return false;
    }

    @Override
    public boolean onStopJob(JobParameters params) { return false; }
}
