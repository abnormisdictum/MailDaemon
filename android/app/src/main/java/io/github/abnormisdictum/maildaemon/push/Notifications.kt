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
import androidx.core.graphics.drawable.IconCompat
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
        for (m in p.messages) post(context, MailNote(m.id, m.from, m.subject, m.account, m.important))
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

    /** What a mail notification shows, and what its buttons need to rebuild it. */
    data class MailNote(val id: String, val from: String, val subject: String, val account: String, val important: Boolean) {
        fun putInto(i: Intent): Intent = i.putExtra(MainActivity.EXTRA_MESSAGE, id).putExtra(EXTRA_FROM, from)
            .putExtra(EXTRA_SUBJECT, subject).putExtra(EXTRA_ACCOUNT, account).putExtra(EXTRA_IMPORTANT, important)

        companion object {
            fun from(i: Intent): MailNote? {
                val id = i.getStringExtra(MainActivity.EXTRA_MESSAGE) ?: return null
                return MailNote(id, i.getStringExtra(EXTRA_FROM).orEmpty(), i.getStringExtra(EXTRA_SUBJECT).orEmpty(),
                    i.getStringExtra(EXTRA_ACCOUNT).orEmpty(), i.getBooleanExtra(EXTRA_IMPORTANT, false))
            }
        }
    }

    /** The notification's buttons: the usual ones, the question about where to delete, or none while it is done. */
    enum class State { Normal, Confirm, Working }

    const val EXTRA_VERB = "verb"
    private const val EXTRA_FROM = "from"
    private const val EXTRA_SUBJECT = "subject"
    private const val EXTRA_ACCOUNT = "account"
    private const val EXTRA_IMPORTANT = "important"
    const val VERB_READ = "read"
    const val VERB_ASK = "ask"
    const val VERB_KEEP = "keep"
    const val VERB_DELETE_HERE = "delete_here"
    const val VERB_DELETE_EVERYWHERE = "delete_everywhere"

    /**
     * Shows a message's notification with its buttons. Android shows at most
     * three, as text (icons are not drawn in notifications since Android 7),
     * so Delete first turns into the question of where to delete: only in
     * MailDaemon, or on the mail server too, as in the web app.
     */
    fun post(context: Context, n: MailNote, state: State = State.Normal, quiet: Boolean = false) {
        val subject = n.subject.ifBlank { "(no subject)" }
        val b = NotificationCompat.Builder(context, if (n.important) CHANNEL_IMPORTANT else CHANNEL_MAIL)
            .setSmallIcon(R.drawable.ic_notification)
            .setContentTitle(n.from.ifBlank { "New mail" })
            .setSubText(n.account.ifBlank { null })
            .setCategory(NotificationCompat.CATEGORY_EMAIL)
            .setPriority(if (n.important) NotificationCompat.PRIORITY_HIGH else NotificationCompat.PRIORITY_DEFAULT)
            .setGroup(GROUP_MAIL)
            .setContentIntent(open(context, n.id))
            .setAutoCancel(true)
            .setOnlyAlertOnce(quiet)
        when (state) {
            State.Normal -> b.setContentText(subject)
                .addAction(openAction(context, n, R.drawable.ic_action_reply, R.string.action_reply, reply = true))
                .addAction(broadcastAction(context, n, VERB_READ, R.drawable.ic_action_read, R.string.action_mark_read, NotificationCompat.Action.SEMANTIC_ACTION_MARK_AS_READ))
                .addAction(broadcastAction(context, n, VERB_ASK, R.drawable.ic_action_delete, R.string.action_delete, NotificationCompat.Action.SEMANTIC_ACTION_DELETE, secure = true))
            State.Confirm -> b.setContentText("Delete “$subject”?")
                .setStyle(NotificationCompat.BigTextStyle().bigText("Delete “$subject”? “Everywhere” also deletes it on the mail server."))
                .addAction(broadcastAction(context, n, VERB_DELETE_HERE, R.drawable.ic_action_delete, R.string.action_delete_here, NotificationCompat.Action.SEMANTIC_ACTION_DELETE, secure = true))
                .addAction(broadcastAction(context, n, VERB_DELETE_EVERYWHERE, R.drawable.ic_action_delete_forever, R.string.action_delete_everywhere, NotificationCompat.Action.SEMANTIC_ACTION_DELETE, secure = true))
                .addAction(broadcastAction(context, n, VERB_KEEP, R.drawable.ic_action_keep, R.string.action_keep, NotificationCompat.Action.SEMANTIC_ACTION_NONE))
            State.Working -> b.setContentText("Working…").setProgress(0, 0, true).setAutoCancel(false)
        }
        notify(context, notificationId(n.id), b.build())
    }

    /** The notification of a message that is dealt with is removed, and its group when it was the last. */
    fun done(context: Context, messageId: String) {
        cancel(context, messageId)
    }

    /** Removes the notification of a message that was opened. */
    fun cancel(context: Context, messageId: String) {
        val nm = NotificationManagerCompat.from(context)
        nm.cancel(notificationId(messageId))
        // The summary stands for the messages that are left.
        val manager = context.getSystemService(NotificationManager::class.java)
        val others = manager.activeNotifications.any { it.id != SUMMARY_ID && it.notification.group == GROUP_MAIL }
        if (!others) nm.cancel(SUMMARY_ID)
    }

    internal fun notificationId(messageId: String) = 1000 + (messageId.hashCode() and 0x3fffffff)

    private fun open(context: Context, messageId: String?, reply: Boolean = false): PendingIntent {
        val i = Intent(context, MainActivity::class.java)
            .setFlags(Intent.FLAG_ACTIVITY_NEW_TASK or Intent.FLAG_ACTIVITY_CLEAR_TOP or Intent.FLAG_ACTIVITY_SINGLE_TOP)
        val action = (if (reply) "reply:" else "open:") + messageId
        if (messageId != null) i.putExtra(MainActivity.EXTRA_MESSAGE, messageId).putExtra(MainActivity.EXTRA_REPLY, reply).setAction(action)
        return PendingIntent.getActivity(context, if (messageId == null) 0 else action.hashCode(), i, PendingIntent.FLAG_IMMUTABLE or PendingIntent.FLAG_UPDATE_CURRENT)
    }

    private fun openAction(context: Context, n: MailNote, icon: Int, label: Int, reply: Boolean) =
        NotificationCompat.Action.Builder(IconCompat.createWithResource(context, icon), context.getString(label), open(context, n.id, reply)).build()

    /**
     * A button that does its work without opening the app. Each message and
     * verb has an action of its own: Android treats intents that differ only
     * in their extras as one.
     */
    private fun broadcastAction(context: Context, n: MailNote, verb: String, icon: Int, label: Int, semantic: Int, secure: Boolean = false): NotificationCompat.Action {
        val action = "$verb:${n.id}"
        val i = n.putInto(Intent(context, NotificationActionReceiver::class.java)).setAction(action).putExtra(EXTRA_VERB, verb)
        val pi = PendingIntent.getBroadcast(context, action.hashCode(), i, PendingIntent.FLAG_IMMUTABLE or PendingIntent.FLAG_UPDATE_CURRENT)
        return NotificationCompat.Action.Builder(IconCompat.createWithResource(context, icon), context.getString(label), pi)
            .setSemanticAction(semantic)
            .setShowsUserInterface(false)
            // Deleting needs the phone to be unlocked.
            .setAuthenticationRequired(secure)
            .build()
    }

    @SuppressLint("MissingPermission") // checked in allowed()
    private fun notify(context: Context, id: Int, n: android.app.Notification) {
        if (allowed(context)) NotificationManagerCompat.from(context).notify(id, n)
    }
}
