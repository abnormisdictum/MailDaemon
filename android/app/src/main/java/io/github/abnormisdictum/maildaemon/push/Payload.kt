package io.github.abnormisdictum.maildaemon.push

import io.github.abnormisdictum.maildaemon.data.json
import kotlinx.serialization.Serializable

/** What the server sends in a notification (see internal/push/notifier.go). */
@Serializable
data class Payload(
    val v: Int = 0,
    val type: String = "",
    val count: Int = 0,
    val messages: List<PayloadMessage> = emptyList(),
    val text: String = "",
) {
    companion object {
        /** Parses a decrypted notification; null if it is not one the app knows. */
        fun parse(content: ByteArray): Payload? {
            val p = try {
                json.decodeFromString(serializer(), content.decodeToString())
            } catch (e: Exception) {
                return null
            }
            return if (p.v == 1 && (p.type == "mail" || p.type == "test")) p else null
        }
    }

    /** How many new messages there are, at least those listed. */
    val total: Int get() = maxOf(count, messages.size)
}

@Serializable
data class PayloadMessage(
    val id: String = "",
    val account: String = "",
    val from: String = "",
    val subject: String = "",
    val important: Boolean = false,
)
