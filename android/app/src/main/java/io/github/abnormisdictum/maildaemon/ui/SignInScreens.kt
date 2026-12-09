package io.github.abnormisdictum.maildaemon.ui

import android.content.Context
import android.content.Intent
import android.net.Uri
import androidx.browser.customtabs.CustomTabsIntent
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.Spacer
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.height
import androidx.compose.foundation.layout.imePadding
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.safeDrawingPadding
import androidx.compose.foundation.layout.widthIn
import androidx.compose.foundation.rememberScrollState
import androidx.compose.foundation.text.KeyboardActions
import androidx.compose.foundation.text.KeyboardOptions
import androidx.compose.foundation.verticalScroll
import androidx.compose.material.icons.Icons
import androidx.compose.material.icons.outlined.Email
import androidx.compose.material3.Button
import androidx.compose.material3.Icon
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.OutlinedButton
import androidx.compose.material3.OutlinedTextField
import androidx.compose.material3.Switch
import androidx.compose.material3.Text
import androidx.compose.material3.TextButton
import androidx.compose.runtime.Composable
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.saveable.rememberSaveable
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.platform.LocalContext
import androidx.compose.ui.text.input.ImeAction
import androidx.compose.ui.text.input.KeyboardType
import androidx.compose.ui.text.input.PasswordVisualTransformation
import androidx.compose.ui.unit.dp

@Composable
private fun SignInFrame(content: @Composable () -> Unit) {
    Column(
        Modifier.fillMaxSize().safeDrawingPadding().imePadding().verticalScroll(rememberScrollState()).padding(24.dp),
        horizontalAlignment = Alignment.CenterHorizontally,
    ) {
        Spacer(Modifier.height(32.dp))
        Icon(Icons.Outlined.Email, contentDescription = null, tint = MaterialTheme.colorScheme.primary, modifier = Modifier.padding(8.dp))
        Column(Modifier.widthIn(max = 420.dp).fillMaxWidth(), verticalArrangement = Arrangement.spacedBy(12.dp)) {
            content()
        }
    }
}

@Composable
fun ServerScreen(m: AppModel) {
    var url by rememberSaveable { mutableStateOf(m.store.serverUrl) }
    var allowHttp by rememberSaveable { mutableStateOf(m.store.allowHttp) }
    SignInFrame {
        Text("Connect to MailDaemon", style = MaterialTheme.typography.headlineSmall)
        Text("Enter the address of your MailDaemon server, as you open it in a browser.", color = MaterialTheme.colorScheme.onSurfaceVariant)
        OutlinedTextField(
            url, { url = it },
            label = { Text("Server address") },
            placeholder = { Text("https://mail.example.com") },
            singleLine = true,
            keyboardOptions = KeyboardOptions(keyboardType = KeyboardType.Uri, imeAction = ImeAction.Go),
            keyboardActions = KeyboardActions(onGo = { m.setServer(url, allowHttp) }),
            modifier = Modifier.fillMaxWidth(),
        )
        Row(verticalAlignment = Alignment.CenterVertically) {
            Column(Modifier.weight(1f)) {
                Text("Allow unencrypted http")
                Text(
                    "Only for a server on your own network: passwords and mail would be readable by others on the way.",
                    style = MaterialTheme.typography.bodySmall,
                    color = MaterialTheme.colorScheme.onSurfaceVariant,
                )
            }
            Switch(allowHttp, { allowHttp = it })
        }
        ErrorText(m.error)
        Button(onClick = { m.setServer(url, allowHttp) }, enabled = !m.busy && url.isNotBlank(), modifier = Modifier.fillMaxWidth()) {
            if (m.busy) SmallSpinner() else Text("Continue")
        }
    }
}

/**
 * Opens a page in the phone's browser (a Custom Tab where the browser
 * offers them). Returns false when the phone has no browser.
 */
fun openCustomTab(context: Context, url: String): Boolean {
    try {
        CustomTabsIntent.Builder().setShowTitle(true).build().launchUrl(context, Uri.parse(url))
        return true
    } catch (e: android.content.ActivityNotFoundException) {
        // No browser with Custom Tabs: any browser.
    }
    return try {
        context.startActivity(Intent(Intent.ACTION_VIEW, Uri.parse(url)).addFlags(Intent.FLAG_ACTIVITY_NEW_TASK))
        true
    } catch (e: android.content.ActivityNotFoundException) {
        false
    }
}

@Composable
fun LoginScreen(m: AppModel) {
    val context = LocalContext.current
    var email by rememberSaveable { mutableStateOf(m.store.lastEmail) }
    var password by rememberSaveable { mutableStateOf("") }
    val step = m.mfaStep
    SignInFrame {
        Text(m.bootstrap.instanceName.ifBlank { "MailDaemon" }, style = MaterialTheme.typography.headlineSmall)
        Text(m.store.serverUrl, color = MaterialTheme.colorScheme.onSurfaceVariant, style = MaterialTheme.typography.bodySmall)
        if (step != null) {
            MfaForm(m, step.methods)
            return@SignInFrame
        }
        OutlinedTextField(
            email, { email = it },
            label = { Text("Email") },
            singleLine = true,
            keyboardOptions = KeyboardOptions(keyboardType = KeyboardType.Email, imeAction = ImeAction.Next),
            modifier = Modifier.fillMaxWidth(),
        )
        OutlinedTextField(
            password, { password = it },
            label = { Text("Password") },
            singleLine = true,
            visualTransformation = PasswordVisualTransformation(),
            keyboardOptions = KeyboardOptions(keyboardType = KeyboardType.Password, imeAction = ImeAction.Go),
            keyboardActions = KeyboardActions(onGo = { m.login(email, password) }),
            modifier = Modifier.fillMaxWidth(),
        )
        ErrorText(m.error)
        Button(
            onClick = { m.login(email, password) },
            enabled = !m.busy && email.isNotBlank() && password.isNotEmpty(),
            modifier = Modifier.fillMaxWidth(),
        ) { if (m.busy) SmallSpinner() else Text("Sign in") }
        if (m.bootstrap.sso) {
            OutlinedButton(
                onClick = {
                    m.startSso(email) { url ->
                        if (!openCustomTab(context, url)) m.error = "Single sign-on needs a web browser, and this phone has none."
                    }
                },
                enabled = !m.busy && email.contains('@'),
                modifier = Modifier.fillMaxWidth(),
            ) { Text("Sign in with single sign-on") }
            Text(
                "Single sign-on opens your organization's sign-in page and comes back here.",
                style = MaterialTheme.typography.bodySmall,
                color = MaterialTheme.colorScheme.onSurfaceVariant,
            )
        }
        TextButton(onClick = { m.changeServer() }) { Text("Use another server") }
    }
}

@Composable
private fun MfaForm(m: AppModel, methods: Map<String, Boolean>) {
    var recovery by rememberSaveable { mutableStateOf(methods["totp"] != true) }
    var code by rememberSaveable { mutableStateOf("") }
    Text("Two-step sign-in", style = MaterialTheme.typography.titleMedium)
    if (methods["totp"] != true && methods["recovery"] != true) {
        Text("Your account only has a passkey as its second step. Sign in with it in the web app, or add an authenticator app there.")
        TextButton(onClick = { m.cancelMfa() }) { Text("Back") }
        return
    }
    Text(
        if (recovery) "Enter one of your recovery codes." else "Enter the 6-digit code from your authenticator app.",
        color = MaterialTheme.colorScheme.onSurfaceVariant,
    )
    OutlinedTextField(
        code, { code = it },
        label = { Text(if (recovery) "Recovery code" else "Code") },
        singleLine = true,
        keyboardOptions = KeyboardOptions(
            keyboardType = if (recovery) KeyboardType.Ascii else KeyboardType.NumberPassword,
            imeAction = ImeAction.Go,
        ),
        keyboardActions = KeyboardActions(onGo = { m.loginMfa(code, recovery) }),
        modifier = Modifier.fillMaxWidth(),
    )
    ErrorText(m.error)
    Button(onClick = { m.loginMfa(code, recovery) }, enabled = !m.busy && code.isNotBlank(), modifier = Modifier.fillMaxWidth()) {
        if (m.busy) SmallSpinner() else Text("Continue")
    }
    Row {
        if (methods["totp"] == true && methods["recovery"] == true) {
            TextButton(onClick = { recovery = !recovery; code = "" }) {
                Text(if (recovery) "Use the authenticator app" else "Use a recovery code")
            }
        }
        TextButton(onClick = { m.cancelMfa() }) { Text("Cancel") }
    }
}

@Composable
fun BlockedScreen(m: AppModel, reason: String) {
    val context = LocalContext.current
    SignInFrame {
        Text("Almost there", style = MaterialTheme.typography.headlineSmall)
        Text(reason)
        Button(onClick = { openCustomTab(context, m.store.serverUrl) }, modifier = Modifier.fillMaxWidth()) { Text("Open the web app") }
        OutlinedButton(onClick = { m.retry() }, modifier = Modifier.fillMaxWidth()) { Text("I have done it") }
        TextButton(onClick = { m.signOut() }) { Text("Sign out") }
    }
}
