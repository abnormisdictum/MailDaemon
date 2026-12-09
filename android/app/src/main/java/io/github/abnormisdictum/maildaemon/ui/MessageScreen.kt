package io.github.abnormisdictum.maildaemon.ui

import android.annotation.SuppressLint
import android.content.ActivityNotFoundException
import android.content.Context
import android.content.Intent
import android.net.Uri
import android.webkit.CookieManager
import android.webkit.WebResourceRequest
import android.webkit.WebResourceResponse
import android.webkit.WebSettings
import android.webkit.WebView
import android.webkit.WebViewClient
import androidx.activity.compose.rememberLauncherForActivityResult
import androidx.activity.result.contract.ActivityResultContracts
import androidx.compose.foundation.clickable
import androidx.compose.foundation.horizontalScroll
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.Spacer
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.heightIn
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.size
import androidx.compose.foundation.layout.width
import androidx.compose.foundation.rememberScrollState
import androidx.compose.foundation.text.selection.SelectionContainer
import androidx.compose.foundation.verticalScroll
import androidx.compose.material.icons.Icons
import androidx.compose.material.icons.automirrored.filled.Forward
import androidx.compose.material.icons.automirrored.filled.Reply
import androidx.compose.material.icons.automirrored.filled.ReplyAll
import androidx.compose.material.icons.filled.Close
import androidx.compose.material.icons.filled.ExpandLess
import androidx.compose.material.icons.filled.ExpandMore
import androidx.compose.material.icons.filled.Star
import androidx.compose.material.icons.outlined.Attachment
import androidx.compose.material.icons.outlined.AutoAwesome
import androidx.compose.material.icons.outlined.Delete
import androidx.compose.material.icons.outlined.Download
import androidx.compose.material.icons.outlined.Image
import androidx.compose.material.icons.outlined.MoreVert
import androidx.compose.material.icons.outlined.StarBorder
import androidx.compose.material3.AssistChip
import androidx.compose.material3.Card
import androidx.compose.material3.CardDefaults
import androidx.compose.material3.DropdownMenu
import androidx.compose.material3.DropdownMenuItem
import androidx.compose.material3.HorizontalDivider
import androidx.compose.material3.Icon
import androidx.compose.material3.IconButton
import androidx.compose.material3.InputChip
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.Scaffold
import androidx.compose.material3.Surface
import androidx.compose.material3.Text
import androidx.compose.material3.TextButton
import androidx.compose.runtime.Composable
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.rememberCoroutineScope
import androidx.compose.runtime.saveable.rememberSaveable
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.platform.LocalContext
import androidx.compose.ui.text.font.FontWeight
import androidx.compose.ui.text.style.TextOverflow
import androidx.compose.ui.unit.dp
import androidx.compose.ui.viewinterop.AndroidView
import androidx.core.content.FileProvider
import io.github.abnormisdictum.maildaemon.MailDaemonApp
import io.github.abnormisdictum.maildaemon.data.Api
import io.github.abnormisdictum.maildaemon.data.ApiException
import io.github.abnormisdictum.maildaemon.data.MailAction
import io.github.abnormisdictum.maildaemon.data.MessageDetail
import io.github.abnormisdictum.maildaemon.data.Part
import io.github.abnormisdictum.maildaemon.data.Target
import io.github.abnormisdictum.maildaemon.data.message
import io.github.abnormisdictum.maildaemon.data.setSeen
import io.github.abnormisdictum.maildaemon.data.summarize
import io.github.abnormisdictum.maildaemon.push.Notifications
import io.github.abnormisdictum.maildaemon.util.Format
import kotlinx.coroutines.launch
import java.io.File

private enum class MsgAsk { Delete, Move, Tag, Importance }

@Composable
fun MessageScreen(m: AppModel, mail: MailModel, id: String) {
    val context = LocalContext.current
    val scope = rememberCoroutineScope()
    var msg by remember(id) { mutableStateOf<MessageDetail?>(null) }
    var error by remember(id) { mutableStateOf<String?>(null) }
    var external by rememberSaveable(id) { mutableStateOf(false) }
    var details by rememberSaveable(id) { mutableStateOf(false) }
    var menu by remember { mutableStateOf(false) }
    var ask by remember { mutableStateOf<MsgAsk?>(null) }
    var summary by remember(id) { mutableStateOf<String?>(null) }
    var summarizing by remember(id) { mutableStateOf(false) }
    var saving by remember { mutableStateOf<Part?>(null) }

    LaunchedEffect(id) {
        Notifications.cancel(context, id)
        try {
            val d = m.api.message(id)
            msg = d
            if (!d.seen) {
                m.api.setSeen(id, true)
                msg = d.copy(seen = true)
                mail.messages.find { it.id == id }?.let { mail.changed(it.copy(seen = true)) }
            }
        } catch (e: ApiException) {
            error = e.message
        }
    }

    val saveLauncher = rememberLauncherForActivityResult(ActivityResultContracts.CreateDocument("application/octet-stream")) { uri ->
        val part = saving ?: return@rememberLauncherForActivityResult
        saving = null
        if (uri == null) return@rememberLauncherForActivityResult
        scope.launch {
            try {
                val bytes = m.api.bytes("/mail/parts/${part.id}/content")
                kotlinx.coroutines.withContext(kotlinx.coroutines.Dispatchers.IO) {
                    context.contentResolver.openOutputStream(uri)?.use { it.write(bytes) }
                }
                m.notice = "Saved ${part.filename.ifBlank { "the attachment" }}."
            } catch (e: Exception) {
                m.notice = e.message ?: "The attachment could not be saved."
            }
        }
    }

    /** Applies an action to this message, updating the screen and the list. */
    fun act(a: MailAction, leave: Boolean = false) {
        val d = msg ?: return
        msg = when (a.type) {
            "star" -> d.copy(starred = true)
            "unstar" -> d.copy(starred = false)
            "importance" -> d.copy(importance = a.importance ?: 0)
            "tag" -> d.copy(tags = (d.tags.orEmpty() + a.tags.orEmpty()).distinct())
            "untag" -> d.copy(tags = d.tags.orEmpty() - a.tags.orEmpty().toSet())
            "unseen" -> d.copy(seen = false)
            else -> d
        }
        mail.apply(Target.Ids(listOf(d.id)), a)
        if (leave) m.back()
    }

    val d = msg
    Scaffold(
        topBar = {
            BackBar("", onBack = { m.back() }) {
                if (d != null) {
                    IconButton(onClick = { m.navigate(Screen.Compose(ComposeMode.Reply, d.id)) }) {
                        Icon(Icons.AutoMirrored.Filled.Reply, contentDescription = "Reply")
                    }
                    IconButton(onClick = { act(MailAction(if (d.starred) "unstar" else "star")) }) {
                        if (d.starred) {
                            Icon(Icons.Filled.Star, "Remove star", tint = MailColors.star)
                        } else {
                            Icon(Icons.Outlined.StarBorder, "Star")
                        }
                    }
                    IconButton(onClick = { ask = MsgAsk.Delete }) { Icon(Icons.Outlined.Delete, contentDescription = "Delete") }
                    Box {
                        IconButton(onClick = { menu = true }) { Icon(Icons.Outlined.MoreVert, contentDescription = "More") }
                        DropdownMenu(menu, { menu = false }) {
                            fun pick(a: () -> Unit): () -> Unit = { menu = false; a() }
                            DropdownMenuItem(text = { Text("Reply all") }, leadingIcon = { Icon(Icons.AutoMirrored.Filled.ReplyAll, null) },
                                onClick = pick { m.navigate(Screen.Compose(ComposeMode.ReplyAll, d.id)) })
                            DropdownMenuItem(text = { Text("Forward") }, leadingIcon = { Icon(Icons.AutoMirrored.Filled.Forward, null) },
                                onClick = pick { m.navigate(Screen.Compose(ComposeMode.Forward, d.id)) })
                            HorizontalDivider()
                            DropdownMenuItem(text = { Text("Mark as unread") }, onClick = pick { act(MailAction("unseen"), leave = true) })
                            DropdownMenuItem(text = { Text("Move…") }, onClick = pick { ask = MsgAsk.Move })
                            DropdownMenuItem(text = { Text("Importance…") }, onClick = pick { ask = MsgAsk.Importance })
                            DropdownMenuItem(text = { Text("Add tags…") }, onClick = pick { ask = MsgAsk.Tag })
                            if (m.ai.available) {
                                HorizontalDivider()
                                DropdownMenuItem(text = { Text("Summarize") }, leadingIcon = { Icon(Icons.Outlined.AutoAwesome, null) }, onClick = pick {
                                    if (summarizing) return@pick
                                    summarizing = true
                                    summary = ""
                                    scope.launch {
                                        try {
                                            summary = m.api.summarize(d.id) { text, _ -> summary = text }
                                        } catch (e: ApiException) {
                                            summary = null
                                            m.notice = e.message
                                        } finally {
                                            summarizing = false
                                        }
                                    }
                                })
                                DropdownMenuItem(text = { Text("Ask AI about this") }, onClick = pick { m.navigate(Screen.Ask(d.accountId, "", d.id)) })
                            }
                        }
                    }
                }
            }
        },
    ) { pad ->
        when {
            d == null && error != null -> Centered(error!!, Modifier.padding(pad))
            d == null -> Loading(Modifier.padding(pad))
            else -> {
                val html = d.view.format == "html" && webViewAvailable(context)
                Column(Modifier.padding(pad).fillMaxSize().let { if (html) it else it.verticalScroll(rememberScrollState()) }) {
                    Header(d, details, onToggle = { details = !details }, onUntag = { act(MailAction("untag", tags = listOf(it))) })
                    summary?.let { s ->
                        Card(Modifier.padding(horizontal = 16.dp, vertical = 4.dp).fillMaxWidth(), colors = CardDefaults.cardColors(containerColor = MaterialTheme.colorScheme.tertiaryContainer)) {
                            Row(Modifier.padding(start = 12.dp, top = 4.dp), verticalAlignment = Alignment.CenterVertically) {
                                Icon(Icons.Outlined.AutoAwesome, null, Modifier.size(16.dp))
                                Text("Summary", style = MaterialTheme.typography.labelLarge, modifier = Modifier.padding(start = 6.dp).weight(1f))
                                if (summarizing) SmallSpinner()
                                IconButton(onClick = { summary = null }, enabled = !summarizing) { Icon(Icons.Filled.Close, "Close summary") }
                            }
                            Text(s.ifBlank { "Thinking…" }, Modifier.padding(start = 12.dp, end = 12.dp, bottom = 12.dp).let { if (html) it.heightIn(max = 220.dp).verticalScroll(rememberScrollState()) else it })
                        }
                    }
                    Attachments(d.attachments, onOpen = { p ->
                        scope.launch {
                            try {
                                openPart(context, m.api, p)
                            } catch (e: ApiException) {
                                m.notice = e.message
                            }
                        }
                    }, onSave = { p ->
                        saving = p
                        saveLauncher.launch(Format.safeFileName(p.filename, "attachment"))
                    })
                    if (html && d.view.remote > 0 && !external) {
                        Surface(color = MaterialTheme.colorScheme.surfaceContainerHigh, modifier = Modifier.fillMaxWidth()) {
                            Row(Modifier.padding(start = 16.dp, end = 8.dp), verticalAlignment = Alignment.CenterVertically) {
                                Icon(Icons.Outlined.Image, null, Modifier.size(18.dp))
                                Text(
                                    buildString {
                                        append(if (d.view.remote == 1) "1 remote image is blocked" else "${d.view.remote} remote images are blocked")
                                        if (d.view.trackers > 0) append(", ${d.view.trackers} of them trackers")
                                        append(".")
                                    },
                                    style = MaterialTheme.typography.bodySmall,
                                    modifier = Modifier.weight(1f).padding(start = 8.dp),
                                )
                                TextButton(onClick = { external = true }) { Text("Show") }
                            }
                        }
                    }
                    HorizontalDivider()
                    if (html && webViewAvailable(context)) {
                        MailWebView(m.api, m.store.serverUrl, "/mail/messages/${d.id}/html?scroll=1" + if (external) "&external=1" else "", Modifier.weight(1f).fillMaxWidth())
                    } else {
                        SelectionContainer {
                            Text(d.textBody.ifBlank { "(no text)" }, Modifier.padding(16.dp), style = MaterialTheme.typography.bodyMedium)
                        }
                    }
                }
            }
        }
    }

    val cur = msg
    if (cur != null) {
        when (ask) {
            MsgAsk.Delete -> DeleteDialog(1, onDismiss = { ask = null }) {
                ask = null
                mail.removed(cur.id)
                act(MailAction("delete", fromServer = it), leave = true)
            }
            MsgAsk.Move -> {
                val tree = mail.tree(cur.accountId)
                ChoiceDialog("Move to", tree.map { it.first }.filter { it.id != cur.mailboxId }, { it.label },
                    indent = { b -> tree.first { it.first.id == b.id }.second }, confirm = "Move", onDismiss = { ask = null }) {
                    ask = null
                    mail.removed(cur.id)
                    act(MailAction("move", mailboxId = it.id), leave = true)
                }
            }
            MsgAsk.Tag -> TextDialog("Add tags", "Tags, separated by commas", confirm = "Add", onDismiss = { ask = null }) { text ->
                ask = null
                val tags = text.split(',').map { it.trim().lowercase() }.filter { it.isNotEmpty() }
                if (tags.isNotEmpty()) act(MailAction("tag", tags = tags))
            }
            MsgAsk.Importance -> ChoiceDialog("Importance", listOf(1, 0, -1), { when (it) { 1 -> "High"; -1 -> "Low"; else -> "Normal" } },
                initial = cur.importance, confirm = "Set", onDismiss = { ask = null }) {
                ask = null
                act(MailAction("importance", importance = it))
            }
            null -> {}
        }
    }
}

@Composable
private fun Header(d: MessageDetail, details: Boolean, onToggle: () -> Unit, onUntag: (String) -> Unit) {
    Column(Modifier.padding(horizontal = 16.dp, vertical = 8.dp)) {
        Row(verticalAlignment = Alignment.Top) {
            if (d.importance > 0) Text("! ", color = MailColors.important, style = MaterialTheme.typography.titleLarge)
            Text(d.subjectText, style = MaterialTheme.typography.titleLarge, modifier = Modifier.weight(1f))
        }
        Spacer(Modifier.size(8.dp))
        Row(verticalAlignment = Alignment.CenterVertically, modifier = Modifier.fillMaxWidth()) {
            Avatar(d.sender)
            Spacer(Modifier.width(12.dp))
            Column(Modifier.weight(1f)) {
                Text(d.sender, fontWeight = FontWeight.SemiBold, maxLines = 1, overflow = TextOverflow.Ellipsis)
                val to = d.addresses("to").joinToString { it.name.ifBlank { it.address } }
                Text(
                    if (details) d.fromAddress else "to ${to.ifBlank { "(no recipients)" }}",
                    style = MaterialTheme.typography.bodySmall,
                    color = MaterialTheme.colorScheme.onSurfaceVariant,
                    maxLines = 1,
                    overflow = TextOverflow.Ellipsis,
                )
            }
            Text(Format.shortDate(d.date), style = MaterialTheme.typography.labelSmall, color = MaterialTheme.colorScheme.onSurfaceVariant)
            IconButton(onClick = onToggle) {
                Icon(if (details) Icons.Filled.ExpandLess else Icons.Filled.ExpandMore, contentDescription = if (details) "Hide details" else "Show details")
            }
        }
        if (details) {
            Column(Modifier.padding(start = 52.dp)) {
                for ((label, field) in listOf("From" to "from", "Reply to" to "reply-to", "To" to "to", "Cc" to "cc", "Bcc" to "bcc")) {
                    val list = d.addresses(field)
                    if (list.isEmpty()) continue
                    DetailLine(label, list.joinToString("\n") { if (it.name.isBlank()) it.address else "${it.name} <${it.address}>" })
                }
                DetailLine("Date", Format.longDate(d.headerDate ?: d.date))
                DetailLine("Size", Format.size(d.size))
            }
        }
        val tags = d.tags.orEmpty()
        if (tags.isNotEmpty()) {
            Row(Modifier.horizontalScroll(rememberScrollState()).padding(top = 4.dp), horizontalArrangement = Arrangement.spacedBy(6.dp)) {
                for (t in tags) {
                    InputChip(
                        selected = false,
                        onClick = { onUntag(t) },
                        label = { Text(t) },
                        trailingIcon = { Icon(Icons.Filled.Close, contentDescription = "Remove tag $t", Modifier.size(16.dp)) },
                    )
                }
            }
        }
    }
}

@Composable
private fun DetailLine(label: String, value: String) {
    Row(Modifier.padding(vertical = 1.dp)) {
        Text(label, style = MaterialTheme.typography.bodySmall, color = MaterialTheme.colorScheme.onSurfaceVariant, modifier = Modifier.width(64.dp))
        SelectionContainer { Text(value, style = MaterialTheme.typography.bodySmall) }
    }
}

@Composable
private fun Attachments(parts: List<Part>, onOpen: (Part) -> Unit, onSave: (Part) -> Unit) {
    if (parts.isEmpty()) return
    Row(Modifier.horizontalScroll(rememberScrollState()).padding(horizontal = 16.dp, vertical = 4.dp), horizontalArrangement = Arrangement.spacedBy(8.dp)) {
        for (p in parts) {
            AssistChip(
                onClick = { onOpen(p) },
                label = {
                    Column {
                        Text(p.filename.ifBlank { p.contentType }, maxLines = 1, overflow = TextOverflow.Ellipsis, modifier = Modifier.width(150.dp))
                        Text(Format.size(p.size), style = MaterialTheme.typography.labelSmall)
                    }
                },
                leadingIcon = { Icon(Icons.Outlined.Attachment, null) },
                trailingIcon = {
                    Icon(Icons.Outlined.Download, contentDescription = "Save ${p.filename}", Modifier.size(20.dp).clickable { onSave(p) })
                },
            )
        }
    }
}

/** Downloads an attachment into the cache and opens it in another app. */
private suspend fun openPart(context: Context, api: Api, p: Part) {
    val dir = File(File(context.cacheDir, MailDaemonApp.ATTACHMENTS), p.id)
    val file = File(dir, Format.safeFileName(p.filename, "attachment"))
    if (!file.exists()) api.download("/mail/parts/${p.id}/content", file)
    val uri = FileProvider.getUriForFile(context, context.packageName + ".files", file)
    val type = p.contentType.substringBefore(';').trim().ifBlank { "application/octet-stream" }
    val view = Intent(Intent.ACTION_VIEW).setDataAndType(uri, type).addFlags(Intent.FLAG_GRANT_READ_URI_PERMISSION)
    try {
        context.startActivity(Intent.createChooser(view, p.filename.ifBlank { "Open with" }))
    } catch (e: ActivityNotFoundException) {
        throw ApiException(io.github.abnormisdictum.maildaemon.data.Problem(detail = "No app on this phone can open this file. Save it instead."))
    }
}

/**
 * Whether this phone has a WebView. Some minimal ROMs have none; messages
 * are then shown as text.
 */
private fun webViewAvailable(context: Context): Boolean = try {
    android.webkit.WebSettings.getDefaultUserAgent(context)
    true
} catch (e: Exception) {
    false
}

/**
 * Shows the server's sanitized HTML for a message. Scripts are off, and the
 * view only talks to the MailDaemon server: remote content is fetched
 * through the server's proxy, and links open in the browser.
 */
@SuppressLint("SetJavaScriptEnabled")
@Composable
private fun MailWebView(api: Api, server: String, path: String, modifier: Modifier) {
    val context = LocalContext.current
    val url = api.url(path)
    val host = remember(server) { Uri.parse(server).host }
    AndroidView(
        modifier = modifier,
        factory = { ctx ->
            WebView(ctx).apply {
                // Fill the space Compose gives it. Without this the WebView is
                // laid out as tall as its content (wrap_content) and Compose
                // cuts it off, so there is nothing left for it to scroll.
                layoutParams = android.view.ViewGroup.LayoutParams(
                    android.view.ViewGroup.LayoutParams.MATCH_PARENT,
                    android.view.ViewGroup.LayoutParams.MATCH_PARENT,
                )
                isVerticalScrollBarEnabled = true
                settings.javaScriptEnabled = false
                settings.allowFileAccess = false
                settings.allowContentAccess = false
                settings.domStorageEnabled = false
                settings.mixedContentMode = WebSettings.MIXED_CONTENT_NEVER_ALLOW
                settings.loadWithOverviewMode = true
                settings.useWideViewPort = true
                settings.builtInZoomControls = true
                settings.displayZoomControls = false
                settings.setSupportMultipleWindows(false)
                // No lookups at Google (Safe Browsing): the view only loads from the server.
                settings.safeBrowsingEnabled = false
                webViewClient = object : WebViewClient() {
                    override fun shouldOverrideUrlLoading(view: WebView, request: WebResourceRequest): Boolean {
                        val u = request.url
                        if (request.isForMainFrame && u.scheme in setOf("http", "https", "mailto")) {
                            try {
                                context.startActivity(Intent(Intent.ACTION_VIEW, u))
                            } catch (e: ActivityNotFoundException) {
                                // nothing can open it
                            }
                        }
                        return true
                    }

                    override fun shouldInterceptRequest(view: WebView, request: WebResourceRequest): WebResourceResponse? {
                        // Everything comes from the server; anything else is refused.
                        if (request.url.host != host) return WebResourceResponse("text/plain", "utf-8", 403, "Forbidden", emptyMap(), null)
                        return null
                    }
                }
            }
        },
        update = { view ->
            if (view.tag != url) {
                view.tag = url
                val cookies = CookieManager.getInstance()
                cookies.setAcceptCookie(true)
                api.sessionCookie?.let { value ->
                    val secure = if (server.startsWith("https://")) "; Secure" else ""
                    cookies.setCookie(server, "${Api.SESSION_COOKIE}=$value; Path=/; HttpOnly$secure") {
                        view.loadUrl(url)
                    }
                } ?: view.loadUrl(url)
            }
        },
    )
}
