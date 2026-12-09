package io.github.abnormisdictum.maildaemon.push

import io.github.abnormisdictum.maildaemon.MailDaemonApp
import kotlinx.coroutines.launch
import org.unifiedpush.android.connector.FailedReason
import org.unifiedpush.android.connector.PushService
import org.unifiedpush.android.connector.data.PushEndpoint
import org.unifiedpush.android.connector.data.PushMessage

/** Receives endpoints and messages from the UnifiedPush distributor. */
class PushReceiverService : PushService() {
    private val app get() = MailDaemonApp.from(this)

    override fun onNewEndpoint(endpoint: PushEndpoint, instance: String) {
        if (instance != Push.INSTANCE) return
        val keys = endpoint.pubKeySet
        if (keys == null) {
            // The server only sends encrypted notifications.
            app.push.onFailed(FailedReason.INTERNAL_ERROR)
            return
        }
        app.scope.launch { app.push.onEndpoint(endpoint.url, keys.pubKey, keys.auth) }
    }

    override fun onMessage(message: PushMessage, instance: String) {
        // Only messages encrypted to this phone's keys are trusted: anything
        // else did not come from the server.
        if (instance != Push.INSTANCE || !message.decrypted) return
        val payload = Payload.parse(message.content) ?: return
        Notifications.show(this, payload)
        if (payload.type == "mail") app.mailArrived.tryEmit(Unit)
    }

    override fun onRegistrationFailed(reason: FailedReason, instance: String) {
        if (instance == Push.INSTANCE) app.push.onFailed(reason)
    }

    override fun onUnregistered(instance: String) {
        if (instance == Push.INSTANCE) app.scope.launch { app.push.onUnregistered() }
    }
}
