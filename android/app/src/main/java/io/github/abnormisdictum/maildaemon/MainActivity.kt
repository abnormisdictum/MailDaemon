package io.github.abnormisdictum.maildaemon

import android.content.Intent
import android.os.Bundle
import androidx.activity.ComponentActivity
import androidx.activity.compose.BackHandler
import androidx.activity.compose.setContent
import androidx.activity.SystemBarStyle
import androidx.activity.enableEdgeToEdge
import androidx.activity.viewModels
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.layout.navigationBarsPadding
import androidx.compose.foundation.layout.padding
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.SnackbarHost
import androidx.compose.material3.SnackbarHostState
import androidx.compose.material3.Surface
import androidx.compose.runtime.Composable
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.remember
import androidx.compose.runtime.saveable.rememberSaveableStateHolder
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.unit.dp
import io.github.abnormisdictum.maildaemon.ui.AppModel
import io.github.abnormisdictum.maildaemon.ui.AskScreen
import io.github.abnormisdictum.maildaemon.ui.BlockedScreen
import io.github.abnormisdictum.maildaemon.ui.ComposeScreen
import io.github.abnormisdictum.maildaemon.ui.Loading
import io.github.abnormisdictum.maildaemon.ui.LoginScreen
import io.github.abnormisdictum.maildaemon.ui.MailDaemonTheme
import io.github.abnormisdictum.maildaemon.ui.MailModel
import io.github.abnormisdictum.maildaemon.ui.MailScreen
import io.github.abnormisdictum.maildaemon.ui.MessageScreen
import io.github.abnormisdictum.maildaemon.ui.Phase
import io.github.abnormisdictum.maildaemon.ui.RuleEditScreen
import io.github.abnormisdictum.maildaemon.ui.RulesScreen
import io.github.abnormisdictum.maildaemon.ui.Screen
import io.github.abnormisdictum.maildaemon.ui.ServerScreen
import io.github.abnormisdictum.maildaemon.ui.isDark
import io.github.abnormisdictum.maildaemon.ui.SettingsScreen

class MainActivity : ComponentActivity() {
    private val model: AppModel by viewModels()

    override fun onCreate(savedInstanceState: Bundle?) {
        enableEdgeToEdge()
        super.onCreate(savedInstanceState)
        if (savedInstanceState == null) handle(intent)
        setContent {
            MailDaemonTheme(model.theme) {
                // Status and navigation bar icons follow the chosen theme, not only the system's.
                val dark = isDark(model.theme)
                LaunchedEffect(dark) {
                    enableEdgeToEdge(
                        statusBarStyle = if (dark) SystemBarStyle.dark(android.graphics.Color.TRANSPARENT)
                        else SystemBarStyle.light(android.graphics.Color.TRANSPARENT, android.graphics.Color.TRANSPARENT),
                        navigationBarStyle = if (dark) SystemBarStyle.dark(android.graphics.Color.TRANSPARENT)
                        else SystemBarStyle.light(LIGHT_SCRIM, DARK_SCRIM),
                    )
                }
                Surface(Modifier.fillMaxSize(), color = MaterialTheme.colorScheme.background) {
                    Root(model)
                }
            }
        }
    }

    override fun onResume() {
        super.onResume()
        // Back from installing a distributor or allowing notifications: try again.
        model.resumed()
    }

    override fun onNewIntent(intent: Intent) {
        super.onNewIntent(intent)
        handle(intent)
    }

    /** Returns from single sign-on, or opens a message from a notification. */
    private fun handle(intent: Intent?) {
        intent ?: return
        val data = intent.data
        if (intent.action == Intent.ACTION_VIEW && data?.scheme == "maildaemon" && data.host == "sso") {
            model.finishSso(data.getQueryParameter("code"), data.getQueryParameter("error"))
            return
        }
        val id = intent.getStringExtra(EXTRA_MESSAGE) ?: return
        if (intent.getBooleanExtra(EXTRA_REPLY, false)) {
            // The Reply button: the reply opens ready to type, and the notification has done its work.
            model.openReply(id)
            io.github.abnormisdictum.maildaemon.push.Notifications.done(this, id)
        } else {
            model.openMessage(id)
        }
        // The same intent must not open the message again when the screen turns.
        intent.removeExtra(EXTRA_MESSAGE)
        intent.removeExtra(EXTRA_REPLY)
    }

    companion object {
        const val EXTRA_MESSAGE = "message_id"
        const val EXTRA_REPLY = "reply"
        private val LIGHT_SCRIM = android.graphics.Color.argb(0xe6, 0xFF, 0xFF, 0xFF)
        private val DARK_SCRIM = android.graphics.Color.argb(0x80, 0x1b, 0x1b, 0x1b)
    }
}

@Composable
private fun Root(m: AppModel) {
    val snackbar = remember { SnackbarHostState() }
    LaunchedEffect(m.notice) {
        val text = m.notice ?: return@LaunchedEffect
        m.notice = null
        snackbar.showSnackbar(text)
    }
    Box(Modifier.fillMaxSize()) {
        when (val phase = m.phase) {
            Phase.Loading -> Loading()
            Phase.Server -> ServerScreen(m)
            Phase.Login -> LoginScreen(m)
            is Phase.Blocked -> BlockedScreen(m, phase.reason)
            Phase.Main -> Main(m)
        }
        SnackbarHost(snackbar, Modifier.align(Alignment.BottomCenter).navigationBarsPadding().padding(bottom = 72.dp))
    }
}

@Composable
private fun Main(m: AppModel) {
    val mail = m.mail ?: return Loading()
    val permission = androidx.activity.compose.rememberLauncherForActivityResult(
        androidx.activity.result.contract.ActivityResultContracts.RequestPermission(),
    ) { m.notifyPermissionAnswered() }
    LaunchedEffect(m.askNotifyPermission) {
        if (m.askNotifyPermission && android.os.Build.VERSION.SDK_INT >= 33) {
            permission.launch(android.Manifest.permission.POST_NOTIFICATIONS)
        }
    }
    BackHandler(enabled = m.stack.size > 1) { m.back() }
    // Keeps each screen's saved state (such as the list's scroll position)
    // while other screens are shown on top of it.
    val saved = rememberSaveableStateHolder()
    val s = m.screen
    saved.SaveableStateProvider("${m.stack.lastIndex}/$s") {
        ShowScreen(m, mail, s)
    }
}

@Composable
private fun ShowScreen(m: AppModel, mail: MailModel, s: Screen) {
    when (s) {
        Screen.Mail -> MailScreen(m, mail)
        is Screen.Message -> MessageScreen(m, mail, s.id)
        is Screen.Compose -> ComposeScreen(m, mail, s.mode, s.messageId)
        is Screen.Ask -> AskScreen(m, mail, s)
        Screen.Rules -> RulesScreen(m)
        is Screen.RuleEdit -> RuleEditScreen(m, mail, s.rule)
        Screen.Settings -> SettingsScreen(m)
    }
}
