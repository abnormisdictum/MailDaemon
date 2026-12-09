package io.github.abnormisdictum.maildaemon

import android.app.Application
import android.content.Context
import io.github.abnormisdictum.maildaemon.data.Api
import io.github.abnormisdictum.maildaemon.data.AppStore
import io.github.abnormisdictum.maildaemon.push.Notifications
import io.github.abnormisdictum.maildaemon.push.Push
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.SupervisorJob
import java.io.File

/** Holds the app's single store, API client and push registration. */
class MailDaemonApp : Application() {
    lateinit var store: AppStore
        private set
    lateinit var api: Api
        private set
    lateinit var push: Push
        private set

    /** New mail was notified; the open list updates its counts. */
    val mailArrived = kotlinx.coroutines.flow.MutableSharedFlow<Unit>(extraBufferCapacity = 1)

    /** For work that outlives a screen, such as registering for notifications. */
    val scope = CoroutineScope(SupervisorJob() + Dispatchers.Main)

    override fun onCreate() {
        super.onCreate()
        store = AppStore(this)
        api = Api(store)
        push = Push(this, store, api)
        Notifications.createChannels(this)
        // Attachments opened earlier are not kept between runs.
        File(cacheDir, ATTACHMENTS).deleteRecursively()
    }

    companion object {
        const val ATTACHMENTS = "attachments"

        fun from(context: Context): MailDaemonApp = context.applicationContext as MailDaemonApp
    }
}
