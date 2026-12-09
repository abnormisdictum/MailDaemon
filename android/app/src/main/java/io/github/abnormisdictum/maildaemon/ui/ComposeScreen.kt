package io.github.abnormisdictum.maildaemon.ui

import android.net.Uri
import android.provider.OpenableColumns
import android.util.Base64
import androidx.activity.compose.BackHandler
import androidx.activity.compose.rememberLauncherForActivityResult
import androidx.activity.result.contract.ActivityResultContracts
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.heightIn
import androidx.compose.foundation.layout.imePadding
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.rememberScrollState
import androidx.compose.foundation.text.KeyboardOptions
import androidx.compose.foundation.verticalScroll
import androidx.compose.material.icons.Icons
import androidx.compose.material.icons.automirrored.filled.Send
import androidx.compose.material.icons.filled.Close
import androidx.compose.material.icons.outlined.AttachFile
import androidx.compose.material.icons.outlined.AutoAwesome
import androidx.compose.material3.AlertDialog
import androidx.compose.material3.DropdownMenu
import androidx.compose.material3.DropdownMenuItem
import androidx.compose.material3.HorizontalDivider
import androidx.compose.material3.Icon
import androidx.compose.material3.IconButton
import androidx.compose.material3.InputChip
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.OutlinedButton
import androidx.compose.material3.OutlinedTextField
import androidx.compose.material3.Scaffold
import androidx.compose.material3.Text
import androidx.compose.material3.TextButton
import androidx.compose.material3.TextField
import androidx.compose.material3.TextFieldDefaults
import androidx.compose.runtime.Composable
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateListOf
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.rememberCoroutineScope
import androidx.compose.runtime.setValue
import androidx.compose.ui.focus.FocusRequester
import androidx.compose.ui.focus.focusRequester
import androidx.compose.ui.text.TextRange
import androidx.compose.ui.text.input.TextFieldValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.graphics.Color
import androidx.compose.ui.platform.LocalContext
import androidx.compose.ui.text.input.KeyboardType
import androidx.compose.ui.unit.dp
import io.github.abnormisdictum.maildaemon.data.ApiException
import io.github.abnormisdictum.maildaemon.data.Attachment
import io.github.abnormisdictum.maildaemon.data.Problem
import io.github.abnormisdictum.maildaemon.data.SendRequest
import io.github.abnormisdictum.maildaemon.data.draft
import io.github.abnormisdictum.maildaemon.data.message
import io.github.abnormisdictum.maildaemon.data.sendMail
import io.github.abnormisdictum.maildaemon.util.Draft
import io.github.abnormisdictum.maildaemon.util.Drafts
import io.github.abnormisdictum.maildaemon.util.Format
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.launch
import kotlinx.coroutines.withContext

/** What the server accepts in one message, attachments included (base64 adds a third). */
private const val MAX_ATTACHMENTS = 24L * 1024 * 1024

private class Picked(val name: String, val type: String, val bytes: ByteArray)

@Composable
fun ComposeScreen(m: AppModel, mail: MailModel, mode: ComposeMode, sourceId: String) {
    val context = LocalContext.current
    val scope = rememberCoroutineScope()
    var draft by remember { mutableStateOf<Draft?>(if (mode == ComposeMode.New) Draft(accountId = mail.accountId.ifEmpty { mail.accounts.firstOrNull()?.id.orEmpty() }) else null) }
    val files = remember { mutableStateListOf<Picked>() }
    var showCc by remember { mutableStateOf(false) }
    var sending by remember { mutableStateOf(false) }
    var error by remember { mutableStateOf<String?>(null) }
    var leaving by remember { mutableStateOf(false) }
    var aiOpen by remember { mutableStateOf(false) }
    var instruction by remember { mutableStateOf("") }
    var drafting by remember { mutableStateOf(false) }
    var original by remember { mutableStateOf<Draft?>(null) }

    LaunchedEffect(mode, sourceId) {
        if (mode == ComposeMode.New) {
            original = draft
            return@LaunchedEffect
        }
        try {
            val src = m.api.message(sourceId)
            val date = Format.longDate(src.headerDate ?: src.date)
            val d = when (mode) {
                ComposeMode.Forward -> {
                    // Forwards carry the original attachments.
                    for (p in src.attachments) {
                        try {
                            files.add(Picked(Format.safeFileName(p.filename, "part-${p.path}"), p.contentType, m.api.bytes("/mail/parts/${p.id}/content")))
                        } catch (e: ApiException) {
                            error = "An attachment could not be loaded: ${e.message}"
                        }
                    }
                    Drafts.forward(src, date)
                }
                else -> Drafts.reply(src, mode == ComposeMode.ReplyAll, mail.accounts.map { it.email }.toSet(), date)
            }
            draft = d
            original = d
            showCc = d.cc.isNotBlank()
        } catch (e: ApiException) {
            error = e.message
        }
    }

    val pick = rememberLauncherForActivityResult(ActivityResultContracts.OpenMultipleDocuments()) { uris ->
        scope.launch {
            for (u in uris) {
                try {
                    val f = withContext(Dispatchers.IO) { read(context, u) }
                    if (files.sumOf { it.bytes.size.toLong() } + f.bytes.size > MAX_ATTACHMENTS) {
                        error = "Attachments can be at most ${Format.size(MAX_ATTACHMENTS)} together."
                        break
                    }
                    files.add(f)
                } catch (e: ApiException) {
                    error = "A file is too large to attach: at most ${Format.size(MAX_ATTACHMENTS)} together."
                } catch (e: Exception) {
                    error = "The file could not be read."
                }
            }
        }
    }

    val dirty = draft != original || files.isNotEmpty() && mode != ComposeMode.Forward
    BackHandler(enabled = dirty && !sending) { leaving = true }

    fun send() {
        val d = draft ?: return
        if (d.to.isBlank() && d.cc.isBlank() && d.bcc.isBlank()) {
            error = "Add at least one recipient."
            return
        }
        sending = true
        error = null
        scope.launch {
            try {
                val atts = withContext(Dispatchers.Default) {
                    files.map { Attachment(it.name, it.type, Base64.encodeToString(it.bytes, Base64.NO_WRAP)) }
                }
                val r = m.api.sendMail(SendRequest(d.accountId, d.to, d.cc, d.bcc, d.subject, d.body, d.inReplyTo, d.references, atts))
                m.notice = r.warning.ifBlank { "Sent." }
                m.back()
            } catch (e: ApiException) {
                error = e.message
            } finally {
                sending = false
            }
        }
    }

    Scaffold(
        topBar = {
            BackBar(
                when (mode) {
                    ComposeMode.New -> "New message"
                    ComposeMode.Reply, ComposeMode.ReplyAll -> "Reply"
                    ComposeMode.Forward -> "Forward"
                },
                onBack = { if (dirty && !sending) leaving = true else m.back() },
            ) {
                IconButton(onClick = { pick.launch(arrayOf("*/*")) }, enabled = !sending) {
                    Icon(Icons.Outlined.AttachFile, contentDescription = "Attach files")
                }
                IconButton(onClick = { send() }, enabled = !sending && draft != null) {
                    if (sending) SmallSpinner() else Icon(Icons.AutoMirrored.Filled.Send, contentDescription = "Send")
                }
            }
        },
    ) { pad ->
        val d = draft
        if (d == null) {
            if (error != null) Centered(error!!, Modifier.padding(pad)) else Loading(Modifier.padding(pad))
            return@Scaffold
        }
        Column(Modifier.padding(pad).fillMaxSize().imePadding().verticalScroll(rememberScrollState())) {
            AccountPicker(mail, d.accountId, enabled = mode == ComposeMode.New) { draft = d.copy(accountId = it) }
            Field("To", d.to, KeyboardType.Email, trailing = {
                if (!showCc) TextButton(onClick = { showCc = true }) { Text("Cc/Bcc") }
            }) { draft = d.copy(to = it) }
            if (showCc) {
                Field("Cc", d.cc, KeyboardType.Email) { draft = d.copy(cc = it) }
                Field("Bcc", d.bcc, KeyboardType.Email) { draft = d.copy(bcc = it) }
            }
            Field("Subject", d.subject, KeyboardType.Text) { draft = d.copy(subject = it) }
            if (files.isNotEmpty()) {
                Row(Modifier.padding(horizontal = 16.dp, vertical = 4.dp), horizontalArrangement = Arrangement.spacedBy(6.dp)) {
                    Column {
                        for (f in files.toList()) {
                            InputChip(
                                selected = false,
                                onClick = { files.remove(f) },
                                label = { Text("${f.name} (${Format.size(f.bytes.size.toLong())})", maxLines = 1) },
                                trailingIcon = { Icon(Icons.Filled.Close, contentDescription = "Remove ${f.name}") },
                            )
                        }
                    }
                }
            }
            if (m.ai.available && mode != ComposeMode.New && mode != ComposeMode.Forward) {
                if (!aiOpen) {
                    TextButton(onClick = { aiOpen = true }, modifier = Modifier.padding(horizontal = 8.dp)) {
                        Icon(Icons.Outlined.AutoAwesome, null)
                        Text("Draft a reply with AI", Modifier.padding(start = 8.dp))
                    }
                } else {
                    Row(Modifier.padding(horizontal = 16.dp, vertical = 4.dp), verticalAlignment = Alignment.CenterVertically) {
                        OutlinedTextField(
                            instruction, { instruction = it.take(1000) },
                            label = { Text("What should it say? (optional)") },
                            placeholder = { Text("Accept, and suggest Tuesday instead") },
                            modifier = Modifier.weight(1f),
                        )
                        OutlinedButton(
                            enabled = !drafting,
                            modifier = Modifier.padding(start = 8.dp),
                            onClick = {
                                drafting = true
                                val quoted = d.body
                                scope.launch {
                                    try {
                                        val text = m.api.draft(sourceId, instruction) { t, thinking ->
                                            draft = draft?.copy(body = (if (thinking && t.isEmpty()) "Writing a draft…" else t) + quoted)
                                        }
                                        draft = draft?.copy(body = text.trimEnd() + quoted)
                                    } catch (e: ApiException) {
                                        draft = draft?.copy(body = quoted)
                                        error = e.message
                                    } finally {
                                        drafting = false
                                    }
                                }
                            },
                        ) { if (drafting) SmallSpinner() else Text("Write") }
                    }
                }
            }
            Box(Modifier.padding(horizontal = 16.dp)) { ErrorText(error) }
            HorizontalDivider()
            // A reply starts with the cursor above the quoted text and the keyboard up.
            var bodyField by remember { mutableStateOf(TextFieldValue(d.body, TextRange(0))) }
            if (bodyField.text != d.body) bodyField = TextFieldValue(d.body, TextRange(0))
            val bodyFocus = remember { FocusRequester() }
            LaunchedEffect(Unit) {
                if (mode == ComposeMode.Reply || mode == ComposeMode.ReplyAll) {
                    try { bodyFocus.requestFocus() } catch (_: IllegalStateException) {}
                }
            }
            TextField(
                bodyField, { bodyField = it; if (it.text != d.body) draft = d.copy(body = it.text) },
                placeholder = { Text("Message") },
                colors = TextFieldDefaults.colors(
                    focusedContainerColor = Color.Transparent,
                    unfocusedContainerColor = Color.Transparent,
                    focusedIndicatorColor = Color.Transparent,
                    unfocusedIndicatorColor = Color.Transparent,
                ),
                modifier = Modifier.fillMaxWidth().heightIn(min = 320.dp).focusRequester(bodyFocus),
            )
        }
    }

    if (leaving) {
        AlertDialog(
            onDismissRequest = { leaving = false },
            title = { Text("Discard this message?") },
            text = { Text("What you have written is not kept.") },
            confirmButton = { TextButton(onClick = { leaving = false; m.back() }) { Text("Discard") } },
            dismissButton = { TextButton(onClick = { leaving = false }) { Text("Keep writing") } },
        )
    }
}

@Composable
private fun Field(label: String, value: String, type: KeyboardType, trailing: (@Composable () -> Unit)? = null, onChange: (String) -> Unit) {
    TextField(
        value, onChange,
        label = { Text(label) },
        singleLine = label == "Subject",
        keyboardOptions = KeyboardOptions(keyboardType = type),
        trailingIcon = trailing,
        colors = TextFieldDefaults.colors(focusedContainerColor = Color.Transparent, unfocusedContainerColor = Color.Transparent),
        modifier = Modifier.fillMaxWidth(),
    )
}

@Composable
private fun AccountPicker(mail: MailModel, accountId: String, enabled: Boolean, onPick: (String) -> Unit) {
    var open by remember { mutableStateOf(false) }
    val a = mail.account(accountId)
    Box {
        TextButton(onClick = { open = true }, enabled = enabled && mail.accounts.size > 1, modifier = Modifier.padding(horizontal = 4.dp)) {
            Text(
                "From: " + (a?.let { if (it.name.isBlank()) it.email else "${it.name} <${it.email}>" } ?: "choose an account"),
                style = MaterialTheme.typography.bodyMedium,
            )
        }
        DropdownMenu(open, { open = false }) {
            for (acc in mail.accounts) {
                DropdownMenuItem(text = { Text(acc.email) }, onClick = { open = false; onPick(acc.id) })
            }
        }
    }
}

/** Reads a file the user picked, with its name and type. */
private fun read(context: android.content.Context, uri: Uri): Picked {
    val cr = context.contentResolver
    var name = "attachment"
    var size = -1L
    cr.query(uri, arrayOf(OpenableColumns.DISPLAY_NAME, OpenableColumns.SIZE), null, null, null)?.use { c ->
        if (c.moveToFirst()) {
            c.getString(0)?.let { name = it }
            if (!c.isNull(1)) size = c.getLong(1)
        }
    }
    if (size > MAX_ATTACHMENTS) throw ApiException(Problem(detail = "too large"))
    val bytes = cr.openInputStream(uri)?.use { input ->
        val out = java.io.ByteArrayOutputStream()
        val buf = ByteArray(64 * 1024)
        while (true) {
            val n = input.read(buf)
            if (n < 0) break
            out.write(buf, 0, n)
            if (out.size() > MAX_ATTACHMENTS) throw ApiException(Problem(detail = "too large"))
        }
        out.toByteArray()
    } ?: throw java.io.IOException("unreadable")
    return Picked(Format.safeFileName(name, "attachment"), cr.getType(uri) ?: "application/octet-stream", bytes)
}
