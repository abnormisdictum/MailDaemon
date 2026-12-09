package io.github.abnormisdictum.maildaemon.ui

import android.app.Activity
import android.content.ActivityNotFoundException
import android.content.ClipData
import android.content.ClipboardManager
import android.content.Context
import android.content.Intent
import android.net.Uri
import android.provider.Settings
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.FlowRow
import androidx.compose.foundation.layout.ExperimentalLayoutApi
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.Spacer
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.size
import androidx.compose.foundation.layout.width
import androidx.compose.material.icons.Icons
import androidx.compose.material.icons.filled.CheckCircle
import androidx.compose.material.icons.outlined.ErrorOutline
import androidx.compose.material.icons.outlined.HourglassEmpty
import androidx.compose.material.icons.outlined.Info
import androidx.compose.material3.Card
import androidx.compose.material3.CardDefaults
import androidx.compose.material3.Icon
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.OutlinedButton
import androidx.compose.material3.Text
import androidx.compose.material3.TextButton
import androidx.compose.runtime.Composable
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.graphics.Color
import androidx.compose.ui.graphics.vector.ImageVector
import androidx.compose.ui.platform.LocalContext
import androidx.compose.ui.unit.dp
import io.github.abnormisdictum.maildaemon.push.Push

/** How a check came out. */
private enum class Mark(val icon: ImageVector) {
    Ok(Icons.Filled.CheckCircle), Warn(Icons.Outlined.ErrorOutline), Info(Icons.Outlined.Info), Wait(Icons.Outlined.HourglassEmpty)
}

@Composable
private fun markColor(m: Mark): Color = when (m) {
    Mark.Ok -> Color(0xFF2E8B57)
    Mark.Warn -> MaterialTheme.colorScheme.error
    Mark.Info, Mark.Wait -> MaterialTheme.colorScheme.onSurfaceVariant
}

@Composable
private fun Check(mark: Mark, title: String, detail: String, actions: @Composable () -> Unit = {}) {
    Row(Modifier.fillMaxWidth().padding(vertical = 6.dp), verticalAlignment = Alignment.Top) {
        Icon(mark.icon, contentDescription = mark.name, tint = markColor(mark), modifier = Modifier.size(20.dp).padding(top = 2.dp))
        Spacer(Modifier.width(10.dp))
        Column(Modifier.weight(1f)) {
            Text(title, style = MaterialTheme.typography.bodyMedium)
            if (detail.isNotBlank()) Text(detail, style = MaterialTheme.typography.bodySmall, color = MaterialTheme.colorScheme.onSurfaceVariant)
            actions()
        }
    }
}

private fun copy(context: Context, text: String) {
    context.getSystemService(ClipboardManager::class.java).setPrimaryClip(ClipData.newPlainText("Push server", text))
}

private fun open(context: Context, uri: String): Boolean = try {
    context.startActivity(Intent(Intent.ACTION_VIEW, Uri.parse(uri)).addFlags(Intent.FLAG_ACTIVITY_NEW_TASK))
    true
} catch (e: ActivityNotFoundException) {
    false
}

/**
 * Each step of getting notifications to this phone, as a check with what
 * to do when it fails, in the manner of Element X's notification
 * troubleshooter; and a button to redo the registration.
 */
@OptIn(ExperimentalLayoutApi::class)
@Composable
fun PushChecks(
    p: Push.State,
    allowed: Boolean,
    distributors: List<String>,
    topics: String,
    onChoose: () -> Unit,
    onRetry: (Activity) -> Unit,
    onOpenDistributor: (Activity) -> Boolean,
    onNotice: (String) -> Unit,
) {
    val context = LocalContext.current
    val activity = context as? Activity
    val gateway = p.gateways.firstOrNull().orEmpty()

    if (p.problem.isNotBlank()) {
        Card(colors = CardDefaults.cardColors(containerColor = MaterialTheme.colorScheme.errorContainer), modifier = Modifier.fillMaxWidth().padding(vertical = 8.dp)) {
            Column(Modifier.padding(12.dp)) {
                Text(p.problem, color = MaterialTheme.colorScheme.onErrorContainer, style = MaterialTheme.typography.bodyMedium)
                FlowRow(horizontalArrangement = Arrangement.spacedBy(8.dp)) {
                    when (p.fix) {
                        Push.Fix.AllowNotifications -> TextButton(onClick = {
                            context.startActivity(Intent(Settings.ACTION_APP_NOTIFICATION_SETTINGS).putExtra(Settings.EXTRA_APP_PACKAGE, context.packageName))
                        }) { Text("Open notification settings") }
                        Push.Fix.InstallDistributor -> TextButton(onClick = {
                            // Opens the phone's app store (F-Droid, Aurora, Play…), if it has one.
                            if (!open(context, "market://details?id=io.heckel.ntfy")) {
                                onNotice("No app store found. Install ntfy (io.heckel.ntfy) from F-Droid or its APK.")
                            }
                        }) { Text("Get ntfy") }
                        Push.Fix.ChooseDistributor -> TextButton(onClick = onChoose) { Text("Choose") }
                        Push.Fix.SetDistributorServer -> {
                            if (gateway.isNotEmpty()) TextButton(onClick = { copy(context, gateway); onNotice("$gateway copied.") }) { Text("Copy server address") }
                            if (activity != null) TextButton(onClick = { if (!onOpenDistributor(activity)) onNotice("The distributor app cannot be opened.") }) {
                                Text("Open ${p.distributor.ifEmpty { "the distributor" }}")
                            }
                        }
                        Push.Fix.Retry, Push.Fix.None -> {}
                    }
                    if (activity != null && p.fix != Push.Fix.ChooseDistributor) TextButton(onClick = { onRetry(activity) }) { Text("Retry") }
                }
            }
        }
    }

    Check(
        if (allowed) Mark.Ok else Mark.Warn,
        "Permission to notify",
        if (allowed) "MailDaemon may show notifications." else "Notifications are turned off for MailDaemon in Android's settings.",
    ) {
        if (!allowed) {
            TextButton(onClick = {
                context.startActivity(Intent(Settings.ACTION_APP_NOTIFICATION_SETTINGS).putExtra(Settings.EXTRA_APP_PACKAGE, context.packageName))
            }) { Text("Open notification settings") }
        }
    }
    Check(
        when {
            p.distributor.isNotEmpty() -> Mark.Ok
            distributors.isEmpty() -> Mark.Warn
            else -> Mark.Wait
        },
        "Distributor app",
        when {
            p.distributor.isNotEmpty() -> p.distributor + if (distributors.size > 1) " (one of ${distributors.size} installed)" else ""
            distributors.isEmpty() -> "None installed. A UnifiedPush distributor such as ntfy receives notifications for MailDaemon."
            else -> "${distributors.size} installed; none chosen yet."
        },
    ) {
        if (distributors.size > 1) TextButton(onClick = onChoose) { Text(if (p.distributor.isEmpty()) "Choose" else "Change") }
    }
    val gatewayOk = p.endpointHost.isNotEmpty() && (p.gateways.isEmpty() || p.gateways.any { Uri.parse(it).host == p.endpointHost })
    Check(
        when {
            p.endpointHost.isEmpty() -> Mark.Wait
            gatewayOk -> Mark.Ok
            else -> Mark.Warn
        },
        "Push server",
        when {
            p.endpointHost.isEmpty() -> "Not registered with the distributor yet." + if (gateway.isNotEmpty()) " Your organization's server is $gateway." else ""
            gatewayOk -> "The distributor uses ${p.endpointHost}, which your organization allows."
            else -> "The distributor uses ${p.endpointHost}, but your organization's server is $gateway."
        },
    ) {
        if (!gatewayOk && gateway.isNotEmpty()) {
            TextButton(onClick = { copy(context, gateway); onNotice("$gateway copied.") }) { Text("Copy $gateway") }
        }
    }
    val topicMark = when (p.topicStatus) {
        "reserved" -> Mark.Ok
        "failed" -> Mark.Warn
        "open", "shared", "unsupported" -> Mark.Info
        else -> Mark.Wait
    }
    Check(
        topicMark,
        "Topic on the push server",
        p.topicNote.ifBlank {
            if (topics == "automatic") "MailDaemon creates this phone's topic on the push server when the phone registers."
            else "Checked when the phone registers."
        },
    )
    Check(
        if (p.registered) Mark.Ok else if (p.wanted) Mark.Wait else Mark.Info,
        "Registered with MailDaemon",
        if (p.registered) p.status else p.status.ifBlank { "Not registered." },
    )
    if (activity != null) {
        OutlinedButton(onClick = { onRetry(activity) }, modifier = Modifier.padding(top = 4.dp)) { Text("Retry registration") }
        Text(
            "Registers this phone again with the distributor app and MailDaemon, for example after changing the distributor's server.",
            style = MaterialTheme.typography.bodySmall,
            color = MaterialTheme.colorScheme.onSurfaceVariant,
        )
    }
}
