package io.github.abnormisdictum.maildaemon.ui

import android.app.Application
import android.webkit.CookieManager
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateListOf
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.setValue
import androidx.lifecycle.AndroidViewModel
import androidx.lifecycle.viewModelScope
import io.github.abnormisdictum.maildaemon.MailDaemonApp
import io.github.abnormisdictum.maildaemon.data.AiStatus
import io.github.abnormisdictum.maildaemon.data.ApiException
import io.github.abnormisdictum.maildaemon.data.Bootstrap
import io.github.abnormisdictum.maildaemon.data.LoginStep
import io.github.abnormisdictum.maildaemon.data.Me
import io.github.abnormisdictum.maildaemon.data.Rule
import io.github.abnormisdictum.maildaemon.data.SsoSecret
import io.github.abnormisdictum.maildaemon.data.accounts
import io.github.abnormisdictum.maildaemon.data.aiStatus
import io.github.abnormisdictum.maildaemon.data.bootstrap
import io.github.abnormisdictum.maildaemon.data.login
import io.github.abnormisdictum.maildaemon.data.logout
import io.github.abnormisdictum.maildaemon.data.me
import io.github.abnormisdictum.maildaemon.data.mfa
import io.github.abnormisdictum.maildaemon.data.ssoFinish
import io.github.abnormisdictum.maildaemon.data.ssoStart
import io.github.abnormisdictum.maildaemon.util.Format
import kotlinx.coroutines.launch

/** The screens inside the app, once signed in. */
sealed interface Screen {
    data object Mail : Screen
    data class Message(val id: String) : Screen
    data class Compose(val mode: ComposeMode = ComposeMode.New, val messageId: String = "") : Screen
    data class Ask(val accountId: String = "", val mailboxId: String = "", val messageId: String = "") : Screen
    data object Rules : Screen
    data class RuleEdit(val rule: Rule) : Screen
    data object Settings : Screen
}

enum class ComposeMode { New, Reply, ReplyAll, Forward }

/** Where the app is: choosing a server, signing in, or in. */
sealed interface Phase {
    data object Loading : Phase
    data object Server : Phase
    data object Login : Phase
    /** Signed in, but the account must first be finished in the web app. */
    data class Blocked(val reason: String) : Phase
    data object Main : Phase
}

/**
 * The state of the whole app: the sign-in, and a stack of screens with
 * the mail list at the bottom.
 */
class AppModel(application: Application) : AndroidViewModel(application) {
    private val app = MailDaemonApp.from(application)
    val store = app.store
    val api = app.api
    val push = app.push

    var phase by mutableStateOf<Phase>(Phase.Loading)
        private set
    var bootstrap by mutableStateOf(Bootstrap())
        private set
    var me by mutableStateOf(Me())
        private set
    var ai by mutableStateOf(AiStatus())
        private set

    val stack = mutableStateListOf<Screen>(Screen.Mail)
    val screen: Screen get() = stack.last()

    /** The mail list, created once per sign-in. */
    var mail by mutableStateOf<MailModel?>(null)
        private set

    /** Light, dark or system, the accent colour, or the wallpaper's colours. */
    var theme by mutableStateOf(ThemeSettings(store.themeMode, store.accent.ifEmpty { "Blue" }, store.wallpaperColors))
        private set

    fun changeTheme(t: ThemeSettings) {
        theme = t
        store.themeMode = t.mode
        store.accent = t.accent
        store.wallpaperColors = t.wallpaper
    }

    /** What swiping a message in the list does. */
    var swipe by mutableStateOf(SwipeSettings(SwipeAction.of(store.swipeRight, SwipeAction.Read), SwipeAction.of(store.swipeLeft, SwipeAction.Archive)))
        private set

    fun changeSwipe(s: SwipeSettings) {
        swipe = s
        store.swipeRight = s.right.key
        store.swipeLeft = s.left.key
    }

    /** A message to tell the user, shown as a snackbar. */
    var notice by mutableStateOf<String?>(null)

    // ---- sign-in ----
    var busy by mutableStateOf(false)
        private set
    var error by mutableStateOf<String?>(null)
    var mfaStep by mutableStateOf<LoginStep?>(null)
        private set

    init {
        // A notification of new mail updates the list's counts, if it is open.
        viewModelScope.launch { app.mailArrived.collect { mail?.newMail() } }
        api.onSignedOut = { viewModelScope.launch { signedOut("Your session ended. Sign in again.") } }
        viewModelScope.launch { start() }
    }

    private suspend fun start() {
        if (store.serverUrl.isEmpty()) {
            phase = Phase.Server
            return
        }
        bootstrap = try {
            api.bootstrap()
        } catch (e: ApiException) {
            Bootstrap()
        }
        if (store.session == null) {
            phase = Phase.Login
            return
        }
        enter()
    }

    /** Loads who is signed in and opens the mail, or reports why it cannot. */
    private suspend fun enter() {
        try {
            me = api.me()
            api.accounts() // fails if the account must first be finished
        } catch (e: ApiException) {
            when (e.code) {
                "password_change_required" -> phase = Phase.Blocked("Choose a new password in the web app first.")
                "mfa_setup_required" -> phase = Phase.Blocked("Your organization requires two-step sign-in. Set it up in the web app first.")
                "unauthenticated" -> phase = Phase.Login
                else -> {
                    // Offline at start: show what can be shown; pull to retry.
                    if (phase != Phase.Loading) throw e
                    phase = Phase.Main
                    notice = e.message
                }
            }
            if (phase != Phase.Main) return
        }
        try {
            ai = api.aiStatus()
        } catch (e: ApiException) {
            ai = AiStatus()
        }
        if (mail == null) mail = MailModel(api, viewModelScope, store) { notice = it }
        stack.clear()
        stack.add(Screen.Mail)
        phase = Phase.Main
        pendingReply?.let { openReply(it) }
        pendingReply = null
        pendingMessage?.let { openMessage(it) }
        pendingMessage = null
        setUpPush()
    }

    /** Android's permission to notify is needed before notifications can be set up. */
    var askNotifyPermission by mutableStateOf(false)
        private set

    /**
     * Sets phone notifications up by itself (see Push.auto), and tells the
     * user once when something needs them.
     */
    fun setUpPush() {
        app.scope.launch {
            val before = push.state.value.problem
            if (push.auto()) {
                askNotifyPermission = true
                return@launch
            }
            val now = push.state.value.problem
            if (now.isNotBlank() && now != before) notice = "Phone notifications need attention: see Settings."
        }
    }

    /** The app came to the front again. */
    fun resumed() {
        val fix = push.state.value.fix
        if (phase == Phase.Main && (fix == io.github.abnormisdictum.maildaemon.push.Push.Fix.AllowNotifications ||
                fix == io.github.abnormisdictum.maildaemon.push.Push.Fix.InstallDistributor)
        ) {
            setUpPush()
        }
    }

    fun notifyPermissionAnswered() {
        askNotifyPermission = false
        push.permissionAsked()
        setUpPush()
    }

    fun setServer(input: String, allowHttp: Boolean) {
        val url = Format.serverUrl(input, allowHttp)
        if (url == null) {
            error = if (input.trim().startsWith("http://", ignoreCase = true) && !allowHttp) {
                "This address is not encrypted. Use https, or allow unencrypted connections."
            } else {
                "Enter the address of your MailDaemon server, such as https://mail.example.com."
            }
            return
        }
        work {
            val old = store.serverUrl
            store.serverUrl = url
            store.allowHttp = allowHttp
            try {
                bootstrap = api.bootstrap()
            } catch (e: ApiException) {
                store.serverUrl = old
                throw e
            }
            if (old != url) store.signOut()
            if (bootstrap.setupRequired) {
                store.serverUrl = old
                throw ApiException(io.github.abnormisdictum.maildaemon.data.Problem(detail = "This server is not set up yet. Open it in a browser first."))
            }
            phase = Phase.Login
        }
    }

    fun changeServer() {
        error = null
        mfaStep = null
        phase = Phase.Server
    }

    fun login(email: String, password: String) = work {
        store.lastEmail = email.trim()
        val step = api.login(email.trim(), password)
        if (step.mfaRequired) mfaStep = step else enter()
    }

    fun loginMfa(code: String, recovery: Boolean) = work {
        val step = mfaStep ?: return@work
        if (recovery) api.mfa(step.mfaToken, recovery = code.trim()) else api.mfa(step.mfaToken, code = code.filter { it.isDigit() })
        mfaStep = null
        enter()
    }

    fun cancelMfa() {
        mfaStep = null
        error = null
    }

    /** Starts single sign-on; the browser returns with [finishSso]. */
    fun startSso(email: String, open: (String) -> Unit) = work {
        store.lastEmail = email.trim()
        val secret = SsoSecret.random()
        val start = api.ssoStart(email.trim(), secret)
        store.ssoVerifier = secret.verifier
        open(start.redirectUrl)
    }

    fun finishSso(code: String?, err: String?) {
        val verifier = store.ssoVerifier
        store.ssoVerifier = ""
        if (err != null || code == null) {
            error = when (err) {
                "expired" -> "The sign-in took too long. Try again."
                "disabled" -> "This account is disabled. Contact your administrator."
                "no_account" -> "There is no MailDaemon user for that sign-in. Ask your administrator."
                "no_email", "unverified" -> "The identity provider did not confirm your email address."
                else -> "Single sign-on failed. Try again."
            }
            return
        }
        if (verifier.isEmpty()) {
            error = "This sign-in was not started here. Try again."
            return
        }
        work {
            api.ssoFinish(code, verifier)
            enter()
        }
    }

    fun retry() {
        phase = Phase.Loading
        viewModelScope.launch { start() }
    }

    fun signOut() {
        viewModelScope.launch {
            push.forget()
            try {
                api.logout()
            } catch (e: ApiException) {
                // The session ends here anyway.
            }
            signedOut(null)
        }
    }

    private fun signedOut(message: String?) {
        store.signOut()
        CookieManager.getInstance().removeAllCookies(null)
        mail = null
        me = Me()
        stack.clear()
        stack.add(Screen.Mail)
        error = message
        if (phase != Phase.Server) phase = Phase.Login
    }

    private fun work(block: suspend () -> Unit) {
        if (busy) return
        busy = true
        error = null
        viewModelScope.launch {
            try {
                block()
            } catch (e: ApiException) {
                error = e.message
            } finally {
                busy = false
            }
        }
    }

    // ---- navigation ----

    private var pendingMessage: String? = null
    private var pendingReply: String? = null

    fun navigate(s: Screen) {
        stack.add(s)
    }

    /** Replaces the current screen, as when a rule is saved. */
    fun replace(s: Screen) {
        stack.removeAt(stack.lastIndex)
        stack.add(s)
    }

    fun back(): Boolean {
        if (stack.size <= 1) return false
        stack.removeAt(stack.lastIndex)
        return true
    }

    /** Opens a message from a notification. */
    fun openMessage(id: String) {
        if (phase != Phase.Main) {
            pendingMessage = id
            return
        }
        if ((screen as? Screen.Message)?.id == id) return
        stack.add(Screen.Message(id))
    }

    /** Opens a reply to a message, ready to be typed, from a notification's Reply button. */
    fun openReply(id: String) {
        if (phase != Phase.Main) {
            pendingReply = id
            return
        }
        if (screen !is Screen.Message || (screen as Screen.Message).id != id) stack.add(Screen.Message(id))
        stack.add(Screen.Compose(ComposeMode.Reply, id))
    }
}
