package io.github.abnormisdictum.maildaemon.push

import android.content.BroadcastReceiver
import android.content.Context
import android.content.Intent
import io.github.abnormisdictum.maildaemon.MailDaemonApp
import io.github.abnormisdictum.maildaemon.data.ApiException
import io.github.abnormisdictum.maildaemon.data.deleteMessage
import io.github.abnormisdictum.maildaemon.data.setSeen
import kotlinx.coroutines.TimeoutCancellationException
import kotlinx.coroutines.launch
import kotlinx.coroutines.withTimeout
import java.io.IOException

/**
 * The buttons of a mail notification that work without opening the app: mark
 * as read, and delete in MailDaemon or on the mail server too. They use the
 * app's own session and talk only to the MailDaemon server.
 */
class NotificationActionReceiver : BroadcastReceiver() {
    override fun onReceive(context: Context, intent: Intent) {
        val verb = intent.getStringExtra(Notifications.EXTRA_VERB) ?: return
        val note = Notifications.MailNote.from(intent) ?: return
        when (verb) {
            Notifications.VERB_ASK -> Notifications.post(context, note, Notifications.State.Confirm, quiet = true)
            Notifications.VERB_KEEP -> Notifications.post(context, note, quiet = true)
            Notifications.VERB_READ, Notifications.VERB_DELETE_HERE, Notifications.VERB_DELETE_EVERYWHERE -> {
                val pending = goAsync()
                val app = MailDaemonApp.from(context)
                app.scope.launch {
                    try {
                        perform(context, verb, note)
                    } finally {
                        pending.finish()
                    }
                }
            }
        }
    }

    private suspend fun perform(context: Context, verb: String, note: Notifications.MailNote) {
        val app = MailDaemonApp.from(context)
        val deleting = verb != Notifications.VERB_READ
        if (deleting) Notifications.post(context, note, Notifications.State.Working, quiet = true)
        try {
            // A broadcast has a few seconds before Android gives up on it.
            withTimeout(TIMEOUT_MS) {
                when (verb) {
                    Notifications.VERB_READ -> app.api.setSeen(note.id, true)
                    Notifications.VERB_DELETE_HERE -> app.api.deleteMessage(note.id, fromServer = false)
                    else -> app.api.deleteMessage(note.id, fromServer = true)
                }
            }
        } catch (e: Exception) {
            if (deleting) Notifications.post(context, note, quiet = true) // the buttons come back
            val what = if (deleting) "delete the message" else "mark the message as read"
            Notifications.status(context, "Could not $what", reason(e))
            return
        }
        Notifications.done(context, note.id)
        // An open list updates its counts.
        app.mailArrived.tryEmit(Unit)
    }

    private fun reason(e: Exception): String = when {
        e is ApiException && e.status == 401 -> "You are signed out. Open MailDaemon to sign in."
        e is ApiException -> e.message ?: "The server refused."
        e is TimeoutCancellationException -> "The server did not answer in time."
        e is IOException -> "No connection to the MailDaemon server."
        else -> e.message ?: "Something went wrong."
    }

    private companion object {
        const val TIMEOUT_MS = 8_000L
    }
}
