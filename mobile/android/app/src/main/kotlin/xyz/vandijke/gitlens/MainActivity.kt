package xyz.vandijke.gitlens

import android.app.NotificationChannel
import android.app.NotificationManager
import android.os.Build
import io.flutter.embedding.android.FlutterActivity
import io.flutter.embedding.engine.FlutterEngine

class MainActivity : FlutterActivity() {
    override fun configureFlutterEngine(flutterEngine: FlutterEngine) {
        super.configureFlutterEngine(flutterEngine)

        // The server's FCM payloads target the "gitlens" notification channel
        // (also declared as the manifest default). Android 8+ drops
        // notifications whose channel does not exist, so create it up front.
        createNotificationChannel()
    }

    private fun createNotificationChannel() {
        if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.O) {
            val channel = NotificationChannel(
                "gitlens",
                "GitLens notifications",
                NotificationManager.IMPORTANCE_HIGH,
            ).apply {
                description = "GitLens activity notifications"
            }
            getSystemService(NotificationManager::class.java).createNotificationChannel(channel)
        }
    }
}
