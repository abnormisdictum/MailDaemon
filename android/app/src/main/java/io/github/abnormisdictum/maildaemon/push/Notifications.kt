package io.github.abnormisdictum.maildaemon.push

import android.Manifest
import android.annotation.SuppressLint
import android.app.NotificationChannel
import android.app.NotificationManager
import android.app.PendingIntent
import android.content.Context
import android.content.Intent
import android.content.pm.PackageManager
import android.os.Build
import androidx.core.app.NotificationCompat
import androidx.core.app.NotificationManagerCompat
import androidx.core.content.ContextCompat
import io.github.abnormisdictum.maildaemon.MainActivity
import io.github.abnormisdictum.maildaemon.R

/** Shows the notifications the server pushes. */
object Notifications {
    private const val CHANNEL_MAIL = "mail"
    private const val CHANNEL_IMPORTANT = "important"
    private const val CHANNEL_STATUS = "status"
    private const val GROUP_MAIL = "io.github.abnormisdictum.maildaemon.MAIL"
    private const val SUMMARY_ID = 1
    private const val STATUS_ID = 2

    fun createChannels(context: Context) {
        val nm = context.getSystemService(NotificationManager::class.java)
        nm.createNotificationChannels(
            listOf(
                NotificationChannel(CHANNEL_MAIL, context.getString(R.string.channel_mail), NotificationManager.IMPORTANCE_DEFAULT)
                    .apply { description = context.getString(R.string.channel_mail_desc) },
                NotificationChannel(CHANNEL_IMPORTANT, context.getString(R.string.channel_important), NotificationManager.IMPORTANCE_HIGH)
                    .apply { description = context.getString(R.string.channel_important_desc) },
                NotificationChannel(CHANNEL_STATUS, context.getString(R.string.channel_status), NotificationManager.IMPORTANCE_LOW)
                    .apply { description = context.getString(R.string.channel_status_desc) },
            ),
        )
    }

    fun allowed(context: Context): Boolean =
        (Build.VERSION.SDK_INT < Build.VERSION_CODES.TIRAMISU ||
            ContextCompat.checkSelfPermission(context, Manifest.permission.POST_NOTIFICATIONS) == PackageManager.PERMISSION_GRANTED) &&
            NotificationManagerCompat.from(context).areNotificationsEnabled()

    fun show(context: Context, p: Payload) {
        if (!allowed(context)) return
        when (p.type) {
            "test" -> status(context, "MailDaemon", p.text.ifBlank { "Notifications work." })
            "mail" -> mail(context, p)
        }
    }

    fun status(context: Context, title: String, text: String) {
        if (!allowed(context)) return
        val n = NotificationCompat.Builder(context, CHANNEL_STATUS)
            .setSmallIcon(R.drawable.ic_notification)
            .setContentTitle(title)
            .setContentText(text)
            .setStyle(NotificationCompat.BigTextStyle().bigText(text))
            .setContentIntent(open(context, null))
            .setAutoCancel(true)
            .build()
        notify(context, STATUS_ID, n)
    }

    private fun mail(context: Context, p: Payload) {
        for (m in p.messages) {
            val title = m.from.ifBlank { "New mail" }
            val text = m.subject.ifBlank { "(no subject)" }
            val n = NotificationCompat.Builder(context, if (m.important) CHANNEL_IMPORTANT else CHANNEL_MAIL)
                .setSmallIcon(R.drawable.ic_notification)
                .setContentTitle(title)
                .setContentText(text)
                .setSubText(m.account.ifBlank { null })
                .setCategory(NotificationCompat.CATEGORY_EMAIL)
                .setPriority(if (m.important) NotificationCompat.PRIORITY_HIGH else NotificationCompat.PRIORITY_DEFAULT)
                .setGroup(GROUP_MAIL)
                .setContentIntent(open(context, m.id))
                .setAutoCancel(true)
                .build()
            notify(context, notificationId(m.id), n)
        }
        val total = p.total
        val unlisted = total - p.messages.size
        if (total > 1 || unlisted > 0) {
            val text = if (total == 1) "1 new message" else "$total new messages"
            val style = NotificationCompat.InboxStyle().setSummaryText(text)
            p.messages.forEach { style.addLine("${it.from.ifBlank { "?" }}: ${it.subject.ifBlank { "(no subject)" }}") }
            val n = NotificationCompat.Builder(context, CHANNEL_MAIL)
                .setSmallIcon(R.drawable.ic_notification)
                .setContentTitle("MailDaemon")
                .setContentText(text)
                .setNumber(total)
                .setStyle(style)
                .setGroup(GROUP_MAIL)
                .setGroupSummary(true)
                .setContentIntent(open(context, null))
                .setAutoCancel(true)
                .build()
            notify(context, SUMMARY_ID, n)
        }
    }

    /** Removes the notification of a message that was opened. */
    fun cancel(context: Context, messageId: String) {
        NotificationManagerCompat.from(context).cancel(notificationId(messageId))
    }

    private fun notificationId(messageId: String) = 1000 + (messageId.hashCode() and 0x3fffffff)

    private fun open(context: Context, messageId: String?): PendingIntent {
        val i = Intent(context, MainActivity::class.java)
            .setFlags(Intent.FLAG_ACTIVITY_NEW_TASK or Intent.FLAG_ACTIVITY_CLEAR_TOP or Intent.FLAG_ACTIVITY_SINGLE_TOP)
        if (messageId != null) i.putExtra(MainActivity.EXTRA_MESSAGE, messageId).setAction("open:$messageId")
        return PendingIntent.getActivity(context, messageId?.hashCode() ?: 0, i, PendingIntent.FLAG_IMMUTABLE or PendingIntent.FLAG_UPDATE_CURRENT)
    }

    @SuppressLint("MissingPermission") // checked in allowed()
    private fun notify(context: Context, id: Int, n: android.app.Notification) {
        if (allowed(context)) NotificationManagerCompat.from(context).notify(id, n)
    }
}
