package io.github.abnormisdictum.maildaemon.data

import kotlinx.serialization.SerialName
import kotlinx.serialization.Serializable

// The JSON the MailDaemon API speaks (see the server's README, "API").

@Serializable
data class Bootstrap(
    @SerialName("setup_required") val setupRequired: Boolean = false,
    @SerialName("instance_name") val instanceName: String = "MailDaemon",
    val sso: Boolean = false,
)

@Serializable
data class User(
    val id: String = "",
    @SerialName("tenant_id") val tenantId: String = "",
    @SerialName("tenant_name") val tenantName: String = "",
    val email: String = "",
    val name: String = "",
    val role: String = "",
    @SerialName("must_change_password") val mustChangePassword: Boolean = false,
    @SerialName("totp_enabled") val totpEnabled: Boolean = false,
)

@Serializable
data class Me(
    val user: User = User(),
    @SerialName("platform_admin") val platformAdmin: Boolean = false,
    @SerialName("mfa_required") val mfaRequired: Boolean = false,
)

@Serializable
data class LoginStep(
    @SerialName("mfa_required") val mfaRequired: Boolean = false,
    @SerialName("mfa_token") val mfaToken: String = "",
    val methods: Map<String, Boolean> = emptyMap(),
)

@Serializable
data class SsoStart(@SerialName("redirect_url") val redirectUrl: String)

@Serializable
data class Session(
    val id: String,
    val sso: Boolean = false,
    val ip: String = "",
    @SerialName("user_agent") val userAgent: String = "",
    @SerialName("last_seen_at") val lastSeenAt: String = "",
    val current: Boolean = false,
)

@Serializable
data class MailAccount(
    val id: String,
    val name: String = "",
    val email: String = "",
    @SerialName("in_protocol") val inProtocol: String = "imap",
    @SerialName("sync_requested") val syncRequested: Boolean = false,
    @SerialName("last_sync_ok_at") val lastSyncOkAt: String? = null,
    @SerialName("last_sync_error") val lastSyncError: String = "",
    @SerialName("pending_changes") val pendingChanges: Int = 0,
    @SerialName("pending_changes_error") val pendingChangesError: String = "",
)

@Serializable
data class Mailbox(
    val id: String,
    @SerialName("account_id") val accountId: String,
    val name: String = "",
    val delimiter: String = "",
    val role: String = "",
    val local: Boolean = false,
    val total: Int = 0,
    val unseen: Int = 0,
) {
    /** The last segment of the folder's path, as the folder list shows it. */
    val label: String
        get() = when {
            role == "inbox" -> "Inbox"
            delimiter.isEmpty() -> name
            else -> name.substringAfterLast(delimiter).ifEmpty { name }
        }
}

@Serializable
data class TagCount(val tag: String, val count: Int = 0)

@Serializable
data class MessageSummary(
    val id: String,
    @SerialName("account_id") val accountId: String = "",
    @SerialName("mailbox_id") val mailboxId: String = "",
    val subject: String = "",
    @SerialName("from_name") val fromName: String = "",
    @SerialName("from_address") val fromAddress: String = "",
    val date: String = "",
    val snippet: String = "",
    @SerialName("has_attachments") val hasAttachments: Boolean = false,
    val seen: Boolean = false,
    val size: Long = 0,
    val starred: Boolean = false,
    val importance: Int = 0,
    val tags: List<String>? = null,
) {
    val sender: String get() = fromName.ifBlank { fromAddress.ifBlank { "(no sender)" } }
    val subjectText: String get() = subject.ifBlank { "(no subject)" }
}

@Serializable
data class MessageList(
    val messages: List<MessageSummary> = emptyList(),
    val next: String = "",
    val total: Int = 0,
)

@Serializable
data class Address(val field: String = "", val name: String = "", val address: String = "")

@Serializable
data class Header(@SerialName("part_path") val partPath: String = "", val name: String = "", val value: String = "")

@Serializable
data class Part(
    val id: String,
    val path: String = "",
    @SerialName("content_type") val contentType: String = "",
    val disposition: String = "",
    val filename: String = "",
    @SerialName("content_id") val contentId: String = "",
    val multipart: Boolean = false,
    @SerialName("content_size") val size: Long = 0,
)

@Serializable
data class View(val format: String = "text", val remote: Int = 0, val trackers: Int = 0)

@Serializable
data class MessageDetail(
    val id: String,
    @SerialName("account_id") val accountId: String = "",
    @SerialName("mailbox_id") val mailboxId: String = "",
    val subject: String = "",
    @SerialName("from_name") val fromName: String = "",
    @SerialName("from_address") val fromAddress: String = "",
    val date: String = "",
    @SerialName("header_date") val headerDate: String? = null,
    val seen: Boolean = false,
    val starred: Boolean = false,
    val importance: Int = 0,
    val tags: List<String>? = null,
    val size: Long = 0,
    @SerialName("message_id") val messageId: String = "",
    val references: String = "",
    @SerialName("text_body") val textBody: String = "",
    val addresses: List<Address>? = null,
    val headers: List<Header>? = null,
    val parts: List<Part>? = null,
    val view: View = View(),
    val viewable: Map<String, String>? = null,
) {
    val sender: String get() = fromName.ifBlank { fromAddress.ifBlank { "(no sender)" } }
    val subjectText: String get() = subject.ifBlank { "(no subject)" }

    fun addresses(field: String): List<Address> = addresses.orEmpty().filter { it.field == field }

    /** Attachments, leaving out images the HTML shows inline. */
    val attachments: List<Part>
        get() = parts.orEmpty().filter { p ->
            val inlineImage = view.format == "html" && p.contentId.isNotEmpty() && p.disposition != "attachment"
            !p.multipart && p.path.isNotEmpty() && !inlineImage &&
                (p.disposition == "attachment" || p.filename.isNotEmpty() || !p.contentType.startsWith("text/"))
        }
}

@Serializable
data class BulkFailure(val id: String = "", val reason: String = "")

@Serializable
data class BulkResult(val done: Int = 0, val failed: List<BulkFailure> = emptyList())

/** One action on messages, as the bulk endpoint takes it. */
@Serializable
data class MailAction(
    val type: String,
    val importance: Int? = null,
    val tags: List<String>? = null,
    @SerialName("mailbox_id") val mailboxId: String? = null,
    @SerialName("from_server") val fromServer: Boolean? = null,
)

@Serializable
data class Attachment(
    val filename: String,
    @SerialName("content_type") val contentType: String,
    val data: String,
)

@Serializable
data class SendRequest(
    @SerialName("account_id") val accountId: String,
    val to: String,
    val cc: String = "",
    val bcc: String = "",
    val subject: String,
    val body: String,
    @SerialName("in_reply_to") val inReplyTo: String = "",
    val references: String = "",
    val attachments: List<Attachment> = emptyList(),
)

@Serializable
data class SendResult(@SerialName("saved_in") val savedIn: String = "", val warning: String = "")

@Serializable
data class AiPermissions(
    val actions: Boolean = false,
    val delete: Boolean = false,
    val rules: Boolean = false,
    @SerialName("auto_tag") val autoTag: Boolean = false,
)

@Serializable
data class AiStatus(
    val available: Boolean = false,
    val reason: String = "",
    val model: String = "",
    val permissions: AiPermissions = AiPermissions(),
)

@Serializable
data class Source(
    val ref: Int = 0,
    val id: String,
    val subject: String = "",
    @SerialName("from_name") val fromName: String = "",
    @SerialName("from_address") val fromAddress: String = "",
    val date: String = "",
)

@Serializable
data class Example(val id: String, val subject: String = "", val from: String = "", val date: String = "")

@Serializable
data class Proposal(
    val id: String = "",
    val kind: String = "",
    val name: String = "",
    val description: String = "",
    val matched: Int = 0,
    val scanned: Int = 0,
    val examples: List<Example> = emptyList(),
    @SerialName("apply_to_existing") val applyToExisting: Boolean = false,
    val error: String = "",
)

@Serializable
data class Outcome(val matched: Int = 0, val changed: Int = 0, val errors: List<String>? = null)

@Serializable
data class ProposalResult(val rule: Rule? = null, val outcome: Outcome? = null)

@Serializable
data class Condition(val field: String = "from", val op: String = "contains", val value: String = "")

@Serializable
data class Rule(
    val id: String = "",
    @SerialName("account_id") val accountId: String? = null,
    val name: String = "",
    val enabled: Boolean = true,
    @SerialName("match_all") val matchAll: Boolean = true,
    val conditions: List<Condition> = emptyList(),
    val actions: List<MailAction> = emptyList(),
    val stop: Boolean = false,
    @SerialName("created_by") val createdBy: String = "user",
    val description: String = "",
)

@Serializable
data class RuleBody(
    val name: String,
    @SerialName("account_id") val accountId: String,
    val enabled: Boolean,
    @SerialName("match_all") val matchAll: Boolean,
    val conditions: List<Condition>,
    val actions: List<MailAction>,
    val stop: Boolean,
)

fun Rule.body() = RuleBody(name, accountId.orEmpty(), enabled, matchAll, conditions, actions, stop)

@Serializable
data class RulePreview(
    val description: String = "",
    val matched: Int = 0,
    val scanned: Int = 0,
    val examples: List<Example> = emptyList(),
)

@Serializable
data class AiScope(val accounts: List<String> = emptyList(), val mailboxes: List<String> = emptyList())

@Serializable
data class Prefs(
    @SerialName("ai_auto_tag") val aiAutoTag: Boolean = false,
    @SerialName("ai_scope") val aiScope: AiScope = AiScope(),
)

@Serializable
data class PushDevice(
    val id: String,
    val name: String = "",
    val endpoint: String = "",
    @SerialName("only_important") val onlyImportant: Boolean = false,
    @SerialName("last_sent_at") val lastSentAt: String? = null,
    @SerialName("last_error") val lastError: String = "",
    /** Whether the server created this phone's topic on the gateway: reserved, open, unsupported or failed. */
    @SerialName("topic_status") val topicStatus: String = "",
    @SerialName("topic_note") val topicNote: String = "",
)

@Serializable
data class PushStatus(
    val available: Boolean = false,
    val reason: String = "",
    val gateways: List<String> = emptyList(),
    /** "automatic" when the server creates topics on the gateway, else "manual". */
    val topics: String = "",
    @SerialName("vapid_public_key") val vapidPublicKey: String = "",
    val devices: List<PushDevice> = emptyList(),
)

@Serializable
data class PushRegistration(
    val name: String,
    val endpoint: String,
    val p256dh: String,
    val auth: String,
    @SerialName("only_important") val onlyImportant: Boolean,
)

/** An RFC 7807 problem, as the API reports errors. */
@Serializable
data class Problem(
    val status: Int = 0,
    val title: String = "",
    val detail: String = "",
    val code: String = "",
    val field: String = "",
)

/** A line of a streamed answer (application/x-ndjson). */
@Serializable
data class StreamEvent(
    val type: String = "",
    val text: String = "",
    val title: String = "",
    val detail: String = "",
)
