package io.github.abnormisdictum.maildaemon.data

import android.util.Base64
import kotlinx.serialization.builtins.ListSerializer
import kotlinx.serialization.json.JsonObject
import kotlinx.serialization.json.JsonPrimitive
import kotlinx.serialization.json.contentOrNull
import kotlinx.serialization.json.jsonObject
import kotlinx.serialization.json.jsonPrimitive
import java.net.URLEncoder
import java.security.MessageDigest
import java.security.SecureRandom

// The API endpoints the app uses, in one place.

fun query(params: Map<String, String>): String =
    params.filterValues { it.isNotEmpty() }.entries.joinToString("&") { (k, v) ->
        URLEncoder.encode(k, "UTF-8") + "=" + URLEncoder.encode(v, "UTF-8")
    }

// ---- signing in ----

suspend fun Api.bootstrap(): Bootstrap = get("/bootstrap")
suspend fun Api.me(): Me = get("/me")

suspend fun Api.login(email: String, password: String): LoginStep =
    send("POST", "/auth/login", jsonOf("email" to email, "password" to password))

suspend fun Api.mfa(token: String, code: String = "", recovery: String = "") =
    call("POST", "/auth/mfa", jsonOf("mfa_token" to token, "code" to code, "recovery_code" to recovery))

suspend fun Api.logout() = call("POST", "/auth/logout")

/** A secret and its S256 hash, binding a single sign-on to this app. */
class SsoSecret(val verifier: String) {
    val challenge: String
        get() = Base64.encodeToString(
            MessageDigest.getInstance("SHA-256").digest(verifier.toByteArray()),
            Base64.URL_SAFE or Base64.NO_PADDING or Base64.NO_WRAP,
        )

    companion object {
        fun random(): SsoSecret {
            val b = ByteArray(32).also { SecureRandom().nextBytes(it) }
            return SsoSecret(Base64.encodeToString(b, Base64.URL_SAFE or Base64.NO_PADDING or Base64.NO_WRAP))
        }
    }
}

suspend fun Api.ssoStart(email: String, secret: SsoSecret): SsoStart =
    send("POST", "/auth/oidc/start", jsonOf("email" to email, "app_challenge" to secret.challenge))

suspend fun Api.ssoFinish(code: String, verifier: String) =
    call("POST", "/auth/oidc/app", jsonOf("code" to code, "verifier" to verifier))

suspend fun Api.sessions(): List<Session> = get("/me/sessions")

// ---- mail ----

suspend fun Api.accounts(): List<MailAccount> = get("/mail/accounts")
suspend fun Api.mailboxes(): List<Mailbox> = get("/mail/mailboxes")
suspend fun Api.tags(): List<TagCount> = get("/mail/tags")
suspend fun Api.messages(params: Map<String, String>): MessageList = get("/mail/messages?" + query(params))
suspend fun Api.message(id: String): MessageDetail = get("/mail/messages/$id")
suspend fun Api.syncAccount(id: String) = call("POST", "/mail/accounts/$id/sync")

suspend fun Api.setSeen(id: String, seen: Boolean) = call("PATCH", "/mail/messages/$id", jsonOf("seen" to seen))

/** Deletes a message in MailDaemon, and on the mail server too if fromServer. */
suspend fun Api.deleteMessage(id: String, fromServer: Boolean) =
    call("DELETE", "/mail/messages/$id?from=" + if (fromServer) "server" else "maildaemon")

/** Which messages an action applies to: some ids, or all matching a filter. */
sealed class Target {
    data class Ids(val ids: List<String>) : Target()
    data class Filter(val filter: Map<String, String>, val count: Int) : Target()

    val size: Int get() = when (this) {
        is Ids -> ids.size
        is Filter -> count
    }
}

suspend fun Api.bulk(target: Target, action: MailAction): BulkResult {
    val a = json.encodeToJsonElement(MailAction.serializer(), action).jsonObject
    val sel = when (target) {
        is Target.Ids -> "ids" to jsonOf("x" to target.ids)["x"]!!
        is Target.Filter -> "filter" to jsonOf("x" to target.filter)["x"]!!
    }
    return send("POST", "/mail/messages/bulk", JsonObject(a + sel))
}

suspend fun Api.createFolder(accountId: String, parentId: String, name: String): Mailbox =
    send("POST", "/mail/mailboxes", jsonOf("account_id" to accountId, "parent_id" to parentId, "name" to name))

suspend fun Api.renameFolder(id: String, name: String): Mailbox = send("PATCH", "/mail/mailboxes/$id", jsonOf("name" to name))
suspend fun Api.deleteFolder(id: String) = call("DELETE", "/mail/mailboxes/$id")

suspend fun Api.sendMail(req: SendRequest): SendResult =
    send("POST", "/mail/send", json.encodeToJsonElement(SendRequest.serializer(), req))

// ---- AI ----

suspend fun Api.aiStatus(): AiStatus = get("/ai/status")

fun JsonObject.str(key: String): String = this[key]?.jsonPrimitive?.contentOrNull ?: ""

suspend fun Api.summarize(messageId: String, onText: (String, Boolean) -> Unit): String =
    stream("/ai/summarize", jsonOf("message_id" to messageId), onText).str("summary")

suspend fun Api.draft(messageId: String, instruction: String, onText: (String, Boolean) -> Unit): String =
    stream("/ai/draft", jsonOf("message_id" to messageId, "instruction" to instruction), onText).str("body")

/** The answer to a question, with the messages it used and maybe a proposal. */
data class Answer(
    val text: String,
    val model: String,
    val sources: List<Source>,
    val proposal: Proposal?,
    val note: String,
    /** How the messages were found: "tools" when the assistant searched itself. */
    val search: String = "",
    val toolCalls: Int = 0,
)

suspend fun Api.ask(
    question: String,
    accountId: String,
    mailboxId: String,
    messageId: String,
    onText: (String, Boolean) -> Unit,
    onStatus: (String) -> Unit = {},
): Answer {
    val done = stream(
        "/ai/ask",
        jsonOf(
            "question" to question, "account_id" to accountId, "mailbox_id" to mailboxId, "message_id" to messageId,
            "time_zone" to java.time.ZoneId.systemDefault().id,
        ),
        onText,
        onStatus,
    )
    val sources = done["sources"]?.let { json.decodeFromJsonElement(ListSerializer(Source.serializer()), it) }.orEmpty()
    val proposal = done["proposal"]?.takeIf { it is JsonObject }?.let { json.decodeFromJsonElement(Proposal.serializer(), it) }
    val calls = done["tool_calls"]?.jsonPrimitive?.contentOrNull?.toIntOrNull() ?: 0
    return Answer(done.str("answer"), done.str("model"), sources, proposal, done.str("search_note"), done.str("search"), calls)
}

suspend fun Api.confirmProposal(id: String): ProposalResult = send("POST", "/ai/proposals/$id")
suspend fun Api.discardProposal(id: String) = call("DELETE", "/ai/proposals/$id")

// ---- rules ----

suspend fun Api.rules(): List<Rule> = get("/mail/rules")

suspend fun Api.saveRule(rule: Rule): Rule {
    val body = json.encodeToJsonElement(RuleBody.serializer(), rule.body())
    return if (rule.id.isEmpty()) send("POST", "/mail/rules", body) else send("PUT", "/mail/rules/${rule.id}", body)
}

suspend fun Api.previewRule(rule: Rule): RulePreview =
    send("POST", "/mail/rules/preview", json.encodeToJsonElement(RuleBody.serializer(), rule.body()))

suspend fun Api.runRule(id: String): Outcome = send("POST", "/mail/rules/$id/run", slow = true)
suspend fun Api.deleteRule(id: String) = call("DELETE", "/mail/rules/$id")

// ---- settings ----

suspend fun Api.prefs(): Prefs = get("/me/prefs")
suspend fun Api.savePrefs(p: Prefs) = call("PUT", "/me/prefs", json.encodeToJsonElement(Prefs.serializer(), p))

suspend fun Api.pushStatus(): PushStatus = get("/me/push")

suspend fun Api.registerPush(deviceId: String, reg: PushRegistration): PushDevice {
    val body = json.encodeToJsonElement(PushRegistration.serializer(), reg)
    return if (deviceId.isEmpty()) send("POST", "/me/push/devices", body) else send("PUT", "/me/push/devices/$deviceId", body)
}

suspend fun Api.deletePush(deviceId: String) = call("DELETE", "/me/push/devices/$deviceId")
suspend fun Api.testPush(deviceId: String) = call("POST", "/me/push/devices/$deviceId/test")

/** JSON true, for bodies built by hand. */
val True = JsonPrimitive(true)
