package io.github.abnormisdictum.maildaemon.ui

import android.Manifest
import android.app.Activity
import android.content.Intent
import android.os.Build
import android.provider.Settings
import androidx.activity.compose.rememberLauncherForActivityResult
import androidx.activity.result.contract.ActivityResultContracts
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.rememberScrollState
import androidx.compose.foundation.verticalScroll
import androidx.compose.material3.Button
import androidx.compose.material3.HorizontalDivider
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.OutlinedButton
import androidx.compose.material3.Scaffold
import androidx.compose.material3.Switch
import androidx.compose.material3.Text
import androidx.compose.material3.TextButton
import androidx.compose.runtime.Composable
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.collectAsState
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.rememberCoroutineScope
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.platform.LocalContext
import androidx.compose.ui.unit.dp
import io.github.abnormisdictum.maildaemon.BuildConfig
import io.github.abnormisdictum.maildaemon.data.ApiException
import io.github.abnormisdictum.maildaemon.data.Prefs
import io.github.abnormisdictum.maildaemon.data.PushStatus
import io.github.abnormisdictum.maildaemon.data.prefs
import io.github.abnormisdictum.maildaemon.data.pushStatus
import io.github.abnormisdictum.maildaemon.data.savePrefs
import io.github.abnormisdictum.maildaemon.push.Notifications
import kotlinx.coroutines.launch

@Composable
private fun Section(title: String) {
    Text(title, style = MaterialTheme.typography.titleSmall, color = MaterialTheme.colorScheme.primary, modifier = Modifier.padding(top = 16.dp, bottom = 4.dp))
}

@Composable
private fun SwitchRow(title: String, help: String, checked: Boolean, enabled: Boolean = true, onChange: (Boolean) -> Unit) {
    Row(verticalAlignment = Alignment.CenterVertically, modifier = Modifier.padding(vertical = 4.dp)) {
        Column(Modifier.weight(1f).padding(end = 12.dp)) {
            Text(title)
            if (help.isNotBlank()) Text(help, style = MaterialTheme.typography.bodySmall, color = MaterialTheme.colorScheme.onSurfaceVariant)
        }
        Switch(checked, onChange, enabled = enabled)
    }
}

@Composable
fun SettingsScreen(m: AppModel) {
    val context = LocalContext.current
    val scope = rememberCoroutineScope()
    val push by m.push.state.collectAsState()
    var server by remember { mutableStateOf<PushStatus?>(null) }
    var prefs by remember { mutableStateOf<Prefs?>(null) }
    var choosing by remember { mutableStateOf(false) }
    var testing by remember { mutableStateOf(false) }
    var allowed by remember { mutableStateOf(Notifications.allowed(context)) }
    LaunchedEffect(push) { allowed = Notifications.allowed(context) }

    LaunchedEffect(Unit) {
        try {
            server = m.api.pushStatus()
        } catch (e: ApiException) {
            server = PushStatus(reason = e.message ?: "")
        }
        try {
            prefs = m.api.prefs()
        } catch (e: ApiException) {
            // only the AI switch needs it
        }
    }

    fun enable(distributor: String?) {
        val activity = context as? Activity ?: return
        scope.launch { m.push.enable(activity, distributor) }
    }

    val permission = rememberLauncherForActivityResult(ActivityResultContracts.RequestPermission()) { ok ->
        allowed = Notifications.allowed(context)
        if (ok) {
            val list = m.push.distributors()
            if (list.size > 1) choosing = true else enable(null)
        }
    }

    fun turnOn() {
        if (Build.VERSION.SDK_INT >= 33 && !Notifications.allowed(context)) {
            permission.launch(Manifest.permission.POST_NOTIFICATIONS)
            return
        }
        val list = m.push.distributors()
        if (list.size > 1 && push.distributor.isEmpty()) choosing = true else enable(null)
    }

    Scaffold(topBar = { BackBar("Settings", onBack = { m.back() }) }) { pad ->
        Column(Modifier.padding(pad).fillMaxSize().verticalScroll(rememberScrollState()).padding(horizontal = 16.dp)) {
            Section("Account")
            Text(m.me.user.name.ifBlank { m.me.user.email })
            Text(m.me.user.email, style = MaterialTheme.typography.bodySmall, color = MaterialTheme.colorScheme.onSurfaceVariant)
            if (m.me.user.tenantName.isNotBlank()) Text("Organization: ${m.me.user.tenantName}", style = MaterialTheme.typography.bodySmall)
            Text("Server: ${m.store.serverUrl}", style = MaterialTheme.typography.bodySmall)
            Row(horizontalArrangement = Arrangement.spacedBy(8.dp), modifier = Modifier.padding(top = 8.dp)) {
                OutlinedButton(onClick = { openCustomTab(context, m.store.serverUrl) }) { Text("Open the web app") }
                OutlinedButton(onClick = { m.signOut() }) { Text("Sign out") }
            }
            Text(
                "Mail accounts, security and organization settings are managed in the web app.",
                style = MaterialTheme.typography.bodySmall,
                color = MaterialTheme.colorScheme.onSurfaceVariant,
                modifier = Modifier.padding(top = 4.dp),
            )

            HorizontalDivider(Modifier.padding(top = 16.dp))
            Section("Notifications")
            val s = server
            when {
                s == null -> SmallSpinner()
                !s.available -> Text(
                    s.reason.ifBlank { "Your organization has not turned on phone notifications. An organization administrator can do so in the web app." },
                    style = MaterialTheme.typography.bodyMedium,
                )
                else -> {
                    SwitchRow(
                        "New mail notifications",
                        "Through UnifiedPush: a distributor app such as ntfy receives them from your organization's push server. " +
                            "They are encrypted for this phone, so the push server cannot read them.",
                        push.wanted,
                    ) { on -> if (on) turnOn() else scope.launch { m.push.disable() } }
                    if (push.wanted) {
                        SwitchRow("Only important mail", "Only starred messages and those marked important.", push.onlyImportant) {
                            scope.launch { m.push.setOnlyImportant(it) }
                        }
                        if (push.distributor.isNotEmpty()) {
                            Row(verticalAlignment = Alignment.CenterVertically) {
                                Text("Distributor: ${push.distributor}", Modifier.weight(1f), style = MaterialTheme.typography.bodySmall)
                                if (m.push.distributors().size > 1) TextButton(onClick = { choosing = true }) { Text("Change") }
                            }
                        }
                    }
                    if (push.wanted || push.problem.isNotBlank()) {
                        PushChecks(
                            p = push,
                            allowed = allowed,
                            distributors = m.push.distributors(),
                            topics = s.topics,
                            onChoose = { choosing = true },
                            onRetry = { activity -> scope.launch { m.push.retry(activity) } },
                            onOpenDistributor = { activity -> m.push.openDistributor(activity) },
                            onNotice = { m.notice = it },
                        )
                    }
                    if (push.registered) {
                        Button(enabled = !testing, onClick = {
                            testing = true
                            scope.launch {
                                try {
                                    m.push.test()
                                    m.notice = "A test notification is on its way."
                                } catch (e: ApiException) {
                                    m.notice = e.message
                                } finally {
                                    testing = false
                                }
                            }
                        }) { if (testing) SmallSpinner() else Text("Send a test notification") }
                    }
                    if (s.gateways.isNotEmpty()) {
                        Text(
                            "Push servers your organization allows: " + s.gateways.joinToString(", "),
                            style = MaterialTheme.typography.bodySmall,
                            color = MaterialTheme.colorScheme.onSurfaceVariant,
                            modifier = Modifier.padding(top = 4.dp),
                        )
                    }
                }
            }

            val p = prefs
            if (m.ai.available && m.ai.permissions.autoTag && p != null) {
                HorizontalDivider(Modifier.padding(top = 16.dp))
                Section("AI")
                SwitchRow("Tag new mail automatically", "The AI adds tags to messages as they arrive.", p.aiAutoTag) { on ->
                    val next = p.copy(aiAutoTag = on)
                    prefs = next
                    scope.launch {
                        try {
                            m.api.savePrefs(next)
                        } catch (e: ApiException) {
                            prefs = p
                            m.notice = e.message
                        }
                    }
                }
            }

            HorizontalDivider(Modifier.padding(top = 16.dp))
            Section("Appearance")
            AppearanceSettings(m.theme) { m.changeTheme(it) }

            HorizontalDivider(Modifier.padding(top = 16.dp))
            Section("Swipe actions")
            SwipeSettingsCard(m.swipe) { m.changeSwipe(it) }

            HorizontalDivider(Modifier.padding(top = 16.dp))
            Section("About")
            Text("MailDaemon for Android ${BuildConfig.VERSION_NAME}", style = MaterialTheme.typography.bodySmall)
            Text(" ", Modifier.padding(bottom = 32.dp))
        }
    }

    if (choosing) {
        val list = m.push.distributors()
        ChoiceDialog("Distributor app", list, { m.push.label(it) }, confirm = "Use", onDismiss = { choosing = false }) {
            choosing = false
            enable(it)
        }
    }
}
