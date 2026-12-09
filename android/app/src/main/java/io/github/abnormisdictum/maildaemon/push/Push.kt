package io.github.abnormisdictum.maildaemon.push

import android.app.Activity
import android.content.Context
import android.content.Intent
import android.content.pm.PackageManager
import android.os.Build
import io.github.abnormisdictum.maildaemon.data.Api
import io.github.abnormisdictum.maildaemon.data.ApiException
import io.github.abnormisdictum.maildaemon.data.AppStore
import io.github.abnormisdictum.maildaemon.data.Problem
import io.github.abnormisdictum.maildaemon.data.PushRegistration
import io.github.abnormisdictum.maildaemon.data.PushStatus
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
 *
 * Setup runs by itself after signing in, as far as it can: it finds the
 * distributor, registers with it, checks that the distributor uses one of
 * the organization's gateways, and registers the phone with the server,
 * which creates the phone's topic on the gateway when it can. Whatever
 * needs the user is reported as a [Problem] with a [Fix]; Settings shows
 * every check and can retry the whole registration.
 */
class Push(private val context: Context, private val store: AppStore, private val api: Api) {
    /** What the user can do about a problem. */
    enum class Fix { AllowNotifications, InstallDistributor, ChooseDistributor, SetDistributorServer, Retry, None }

    data class State(
        val wanted: Boolean = false,
        val registered: Boolean = false,
        val onlyImportant: Boolean = false,
        val status: String = "",
        val distributor: String = "",
        val distributorPackage: String = "",
        val endpointHost: String = "",
        val gateways: List<String> = emptyList(),
        val topicStatus: String = "",
        val topicNote: String = "",
        val problem: String = "",
        val fix: Fix = Fix.None,
    )

    private val _state = MutableStateFlow(read())
    val state: StateFlow<State> = _state.asStateFlow()
    private val lock = Mutex()

    /** Set while the registration is redone, so the unregistration it causes is not taken as the user's. */
    @Volatile
    private var redoing = false

    private fun saved(): PushRegistration? = store.pushEndpoint.takeIf { it.isNotEmpty() }?.let {
        try {
            json.decodeFromString(PushRegistration.serializer(), it)
        } catch (e: Exception) {
            null
        }
    }

    private fun read(): State {
        val pkg = UnifiedPush.getAckDistributor(context).orEmpty()
        return State(
            wanted = store.pushWanted,
            registered = store.pushDeviceId.isNotEmpty(),
            onlyImportant = store.pushOnlyImportant,
            status = store.pushStatus,
            distributor = if (pkg.isEmpty()) "" else label(pkg),
            distributorPackage = pkg,
            endpointHost = saved()?.endpoint?.let { host(it) }.orEmpty(),
            gateways = store.pushGateways.split(',').filter { it.isNotBlank() },
            topicStatus = store.pushTopicStatus,
            topicNote = store.pushTopicNote,
            problem = store.pushProblem,
            fix = runCatching { Fix.valueOf(store.pushFix) }.getOrDefault(Fix.None),
        )
    }

    private fun refresh() {
        _state.value = read()
    }

    private fun status(text: String) {
        store.pushStatus = text
        refresh()
    }

    private fun problem(text: String, fix: Fix) {
        store.pushProblem = text
        store.pushFix = fix.name
        refresh()
    }

    private fun clearProblem() = problem("", Fix.None)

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

    /** Opens the distributor app, for changing its server. */
    fun openDistributor(activity: Activity): Boolean {
        val pkg = state.value.distributorPackage.ifEmpty { distributors().firstOrNull() } ?: return false
        val intent = context.packageManager.getLaunchIntentForPackage(pkg) ?: return false
        activity.startActivity(intent.addFlags(Intent.FLAG_ACTIVITY_NEW_TASK))
        return true
    }

    private suspend fun serverStatus(): PushStatus? = try {
        api.pushStatus().also { store.pushGateways = it.gateways.joinToString(",") }
    } catch (e: ApiException) {
        status(e.message ?: "The server could not be asked.")
        null
    }

    /**
     * Sets notifications up by itself after signing in, unless the user
     * turned them off. It returns true when Android's permission to notify
     * is needed first: the caller asks for it and calls this again.
     */
    suspend fun auto(): Boolean {
        if (store.pushOffByUser || store.session == null) return false
        val st = serverStatus() ?: return false
        if (!st.available) {
            if (store.pushWanted) status(st.reason)
            return false
        }
        if (!Notifications.allowed(context)) {
            if (Build.VERSION.SDK_INT >= 33 && !store.pushAskedPermission) return true
            problem("Notifications are turned off for MailDaemon in Android's settings.", Fix.AllowNotifications)
            return false
        }
        store.pushWanted = true
        val ack = UnifiedPush.getAckDistributor(context)
        if (ack != null && saved() != null) {
            sync() // already set up: refresh the server's record and the topic
            return false
        }
        val list = distributors()
        when {
            ack != null -> register(st.vapidPublicKey)
            list.isEmpty() -> problem(
                "No UnifiedPush distributor app is installed. Install ntfy (or another distributor), set its server to " +
                    st.gateways.firstOrNull().orEmpty() + ", then retry.",
                Fix.InstallDistributor,
            )
            list.size == 1 -> {
                UnifiedPush.saveDistributor(context, list[0])
                register(st.vapidPublicKey)
            }
            else -> problem("Several UnifiedPush distributor apps are installed. Choose one.", Fix.ChooseDistributor)
        }
        return false
    }

    fun permissionAsked() {
        store.pushAskedPermission = true
    }

    /**
     * Turns notifications on with the given distributor, or the current or
     * default one when null. The distributor answers later through
     * [PushReceiverService], which calls [onEndpoint].
     */
    suspend fun enable(activity: Activity, distributor: String?) {
        store.pushWanted = true
        store.pushOffByUser = false
        clearProblem()
        val st = serverStatus() ?: return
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
                problem("No UnifiedPush distributor app was found. Install one, such as ntfy, and retry.", Fix.InstallDistributor)
            }
        }
    }

    /**
     * Redoes the whole registration: drops this phone's endpoint at the
     * distributor and on the server and asks the distributor for a new one,
     * for instance after its server was changed.
     */
    suspend fun retry(activity: Activity) {
        store.pushOffByUser = false
        store.pushWanted = true
        clearProblem()
        val st = serverStatus() ?: return
        if (!st.available) {
            status(st.reason)
            return
        }
        if (UnifiedPush.getAckDistributor(context) == null) {
            enable(activity, null)
            return
        }
        redoing = true
        forget()
        store.pushEndpoint = ""
        store.pushTopicStatus = ""
        store.pushTopicNote = ""
        UnifiedPush.unregister(context, INSTANCE)
        register(st.vapidPublicKey)
    }

    private fun register(vapid: String) {
        try {
            UnifiedPush.register(context, INSTANCE, "MailDaemon", vapid.ifBlank { null })
            status("Waiting for the distributor app…")
        } catch (e: UnifiedPush.VapidNotValidException) {
            redoing = false
            problem("The server's push key is not valid.", Fix.Retry)
        }
    }

    /** Turns notifications off, here and on the server. */
    suspend fun disable() {
        store.pushWanted = false
        store.pushOffByUser = true
        forget()
        UnifiedPush.unregister(context, INSTANCE)
        store.pushEndpoint = ""
        store.pushTopicStatus = ""
        store.pushTopicNote = ""
        clearProblem()
        status("")
    }

    suspend fun setOnlyImportant(v: Boolean) {
        store.pushOnlyImportant = v
        refresh()
        sync()
    }

    /** The distributor gave a new endpoint (or the same one again). */
    suspend fun onEndpoint(url: String, p256dh: String, auth: String) {
        redoing = false
        store.pushEndpoint = json.encodeToString(PushRegistration.serializer(), PushRegistration(deviceName(), url, p256dh, auth, false))
        refresh()
        sync()
    }

    /** The organization's gateway that an endpoint is under, or null. */
    private fun allowed(endpoint: String, gateways: List<String>): Boolean =
        gateways.isEmpty() || gateways.any { g -> endpoint.startsWith(g.trimEnd('/') + "/") || endpoint == g }

    /**
     * Registers this phone's endpoint with the server, if notifications
     * are wanted and the app is signed in. Called on new endpoints, after
     * signing in, and when settings change.
     */
    suspend fun sync() = lock.withLock {
        if (!store.pushWanted || store.session == null) return@withLock
        val reg = saved()?.copy(onlyImportant = store.pushOnlyImportant) ?: return@withLock
        val gateways = store.pushGateways.split(',').filter { it.isNotBlank() }
        if (!allowed(reg.endpoint, gateways)) {
            val name = state.value.distributor.ifEmpty { "The distributor app" }
            problem(
                "$name uses ${host(reg.endpoint)}, but your organization's push server is ${gateways.joinToString(" or ")}. " +
                    "In $name, set the server to ${gateways.first()} (in ntfy: Settings → Default server), then retry.",
                Fix.SetDistributorServer,
            )
            status("Not registered: wrong push server")
            return@withLock
        }
        for (attempt in 0..1) {
            try {
                val dev = api.registerPush(store.pushDeviceId, reg)
                store.pushDeviceId = dev.id
                store.pushTopicStatus = dev.topicStatus
                store.pushTopicNote = dev.topicNote
                if (dev.topicStatus == "failed") problem(dev.topicNote, Fix.Retry) else clearProblem()
                status("On — through ${host(reg.endpoint)}")
                return@withLock
            } catch (e: ApiException) {
                if (e.status == 404 && store.pushDeviceId.isNotEmpty() && attempt == 0) {
                    store.pushDeviceId = "" // removed on the server: register anew
                    continue
                }
                problem(e.message ?: "The server did not accept this phone.", Fix.Retry)
                status("Not registered")
                return@withLock
            }
        }
    }

    suspend fun onUnregistered() {
        if (redoing) return // part of retry(); a new endpoint follows
        forget()
        store.pushEndpoint = ""
        if (store.pushWanted) {
            store.pushWanted = false
            problem("The distributor app ended the registration.", Fix.Retry)
        }
        status("")
    }

    fun onFailed(reason: FailedReason) {
        redoing = false
        when (reason) {
            FailedReason.NETWORK -> status("The distributor app has no connection; it will try again.")
            FailedReason.ACTION_REQUIRED -> problem("Open the distributor app: it needs your attention.", Fix.SetDistributorServer)
            FailedReason.VAPID_REQUIRED -> problem("The distributor app needs a push key the server did not give.", Fix.Retry)
            FailedReason.INTERNAL_ERROR -> problem("The distributor app could not register. Retry.", Fix.Retry)
        }
    }

    suspend fun test() {
        val id = store.pushDeviceId
        if (id.isEmpty()) throw ApiException(Problem(detail = "This phone is not registered yet."))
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
        refresh()
    }

    private fun host(endpoint: String): String = android.net.Uri.parse(endpoint).host ?: endpoint

    private fun deviceName(): String =
        listOf(Build.MANUFACTURER, Build.MODEL).filter { it.isNotBlank() }.distinct().joinToString(" ")
            .replaceFirstChar { it.uppercase() }.take(80).ifBlank { "Android phone" }

    companion object {
        const val INSTANCE = "default"
    }
}
