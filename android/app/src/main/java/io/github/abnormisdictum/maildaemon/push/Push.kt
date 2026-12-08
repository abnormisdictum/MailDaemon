package io.github.abnormisdictum.maildaemon.push

import android.app.Activity
import android.content.Context
import android.content.pm.PackageManager
import android.os.Build
import io.github.abnormisdictum.maildaemon.data.Api
import io.github.abnormisdictum.maildaemon.data.ApiException
import io.github.abnormisdictum.maildaemon.data.AppStore
import io.github.abnormisdictum.maildaemon.data.PushRegistration
import io.github.abnormisdictum.maildaemon.data.deletePush
import io.github.abnormisdictum.maildaemon.data.json
import io.github.abnormisdictum.maildaemon.data.pushStatus
import io.github.abnormisdictum.maildaemon.data.registerPush
import io.github.abnormisdictum.maildaemon.data.testPush
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.StateFlow
import kotlinx.coroutines.flow.asStateFlow
import kotlinx.coroutines.sync.Mutex
import kotlinx.coroutines.sync.withLock
import org.unifiedpush.android.connector.FailedReason
import org.unifiedpush.android.connector.UnifiedPush

/**
 * Notifications through UnifiedPush. A distributor app on the phone (such
 * as ntfy) holds the connection to the organization's push gateway; the
 * server encrypts each notification to this phone's keys (RFC 8291) and
 * signs its requests with VAPID (RFC 8292), so the gateway sees neither the
 * content nor can anyone else push to the endpoint.
 */
class Push(private val context: Context, private val store: AppStore, private val api: Api) {
    data class State(
        val wanted: Boolean = false,
        val registered: Boolean = false,
        val onlyImportant: Boolean = false,
        val status: String = "",
        val distributor: String = "",
    )

    private val _state = MutableStateFlow(read())
    val state: StateFlow<State> = _state.asStateFlow()
    private val lock = Mutex()

    private fun read() = State(
        wanted = store.pushWanted,
        registered = store.pushDeviceId.isNotEmpty(),
        onlyImportant = store.pushOnlyImportant,
        status = store.pushStatus,
        distributor = UnifiedPush.getAckDistributor(context)?.let { label(it) }.orEmpty(),
    )

    private fun status(text: String) {
        store.pushStatus = text
        _state.value = read()
    }

    /** The distributor apps installed (package names). */
    fun distributors(): List<String> = UnifiedPush.getDistributors(context)

    /** A distributor's name as the launcher shows it. */
    fun label(pkg: String): String = try {
        val pm = context.packageManager
        val info = if (Build.VERSION.SDK_INT >= 33) {
            pm.getApplicationInfo(pkg, PackageManager.ApplicationInfoFlags.of(0))
        } else {
            @Suppress("DEPRECATION")
            pm.getApplicationInfo(pkg, 0)
        }
        pm.getApplicationLabel(info).toString()
    } catch (e: PackageManager.NameNotFoundException) {
        pkg
    }

    /**
     * Turns notifications on with the given distributor, or the current or
     * default one when null. The distributor answers later through
     * [PushReceiverService], which calls [onEndpoint].
     */
    suspend fun enable(activity: Activity, distributor: String?) {
        store.pushWanted = true
        val st = try {
            api.pushStatus()
        } catch (e: ApiException) {
            status(e.message ?: "The server could not be asked.")
            return
        }
        if (!st.available) {
            status(st.reason.ifBlank { "Your organization has not turned on phone notifications." })
            return
        }
        if (distributor != null) {
            UnifiedPush.saveDistributor(context, distributor)
            register(st.vapidPublicKey)
            return
        }
        UnifiedPush.tryUseCurrentOrDefaultDistributor(activity) { ok ->
            if (ok) {
                register(st.vapidPublicKey)
            } else {
                status("No UnifiedPush distributor app was found. Install one, such as ntfy, and try again.")
            }
        }
    }

    private fun register(vapid: String) {
        try {
            UnifiedPush.register(context, INSTANCE, "MailDaemon", vapid.ifBlank { null })
            status("Waiting for the distributor app…")
        } catch (e: UnifiedPush.VapidNotValidException) {
            status("The server's push key is not valid.")
        }
    }

    /** Turns notifications off, here and on the server. */
    suspend fun disable() {
        store.pushWanted = false
        forget()
        UnifiedPush.unregister(context, INSTANCE)
        store.pushEndpoint = ""
        status("")
    }

    suspend fun setOnlyImportant(v: Boolean) {
        store.pushOnlyImportant = v
        _state.value = read()
        sync()
    }

    /** The distributor gave a new endpoint (or the same one again). */
    suspend fun onEndpoint(url: String, p256dh: String, auth: String) {
        store.pushEndpoint = json.encodeToString(PushRegistration.serializer(), PushRegistration(deviceName(), url, p256dh, auth, false))
        sync()
    }

    /**
     * Registers this phone's endpoint with the server, if notifications
     * are wanted and the app is signed in. Called on new endpoints, after
     * signing in, and when settings change.
     */
    suspend fun sync() = lock.withLock {
        if (!store.pushWanted || store.session == null) return@withLock
        val saved = store.pushEndpoint.takeIf { it.isNotEmpty() } ?: return@withLock
        val reg = try {
            json.decodeFromString(PushRegistration.serializer(), saved).copy(onlyImportant = store.pushOnlyImportant)
        } catch (e: Exception) {
            return@withLock
        }
        for (attempt in 0..1) {
            try {
                val dev = api.registerPush(store.pushDeviceId, reg)
                store.pushDeviceId = dev.id
                status("On" + gateway(reg.endpoint))
                return@withLock
            } catch (e: ApiException) {
                if (e.status == 404 && store.pushDeviceId.isNotEmpty() && attempt == 0) {
                    store.pushDeviceId = "" // removed on the server: register anew
                    continue
                }
                status(e.message ?: "The server did not accept this phone.")
                return@withLock
            }
        }
    }

    suspend fun onUnregistered() {
        forget()
        store.pushEndpoint = ""
        if (store.pushWanted) {
            store.pushWanted = false
            status("The distributor app ended the registration.")
        } else {
            status("")
        }
    }

    fun onFailed(reason: FailedReason) {
        status(
            when (reason) {
                FailedReason.NETWORK -> "The distributor app has no connection; it will try again."
                FailedReason.ACTION_REQUIRED -> "Open the distributor app: it needs your attention."
                FailedReason.VAPID_REQUIRED -> "The distributor app needs a push key the server did not give."
                FailedReason.INTERNAL_ERROR -> "The distributor app could not register. Try again."
            },
        )
    }

    suspend fun test() {
        val id = store.pushDeviceId
        if (id.isEmpty()) throw ApiException(io.github.abnormisdictum.maildaemon.data.Problem(detail = "This phone is not registered yet."))
        api.testPush(id)
    }

    /** Removes this phone from the server, before signing out. */
    suspend fun forget() {
        val id = store.pushDeviceId
        if (id.isEmpty()) return
        try {
            api.deletePush(id)
        } catch (e: ApiException) {
            // Already gone, or the server is unreachable: the server
            // removes devices whose endpoint stops working.
        }
        store.pushDeviceId = ""
        _state.value = read()
    }

    private fun gateway(endpoint: String): String =
        android.net.Uri.parse(endpoint).host?.let { " — through $it" }.orEmpty()

    private fun deviceName(): String =
        listOf(Build.MANUFACTURER, Build.MODEL).filter { it.isNotBlank() }.distinct().joinToString(" ")
            .replaceFirstChar { it.uppercase() }.take(80).ifBlank { "Android phone" }

    companion object {
        const val INSTANCE = "default"
    }
}
