import java.util.Properties

plugins {
    alias(libs.plugins.android.application)
    alias(libs.plugins.kotlin.compose)
    alias(libs.plugins.kotlin.serialization)
}

// Release signing comes from the environment (CI secrets) or from
// keystore.properties next to this file; without either, release builds
// are left unsigned and the debug build is the one to install.
val keystoreProps = Properties().apply {
    val f = rootProject.file("keystore.properties")
    if (f.exists()) f.inputStream().use { load(it) }
}
fun signingValue(env: String, prop: String): String? = System.getenv(env)?.takeIf { it.isNotBlank() } ?: keystoreProps.getProperty(prop)
val storeFilePath = signingValue("MD_KEYSTORE_FILE", "storeFile")

android {
    namespace = "io.github.abnormisdictum.maildaemon"
    // Compose 1.13 needs the Android 17 QPR SDK (API 37.1).
    compileSdk {
        version = release(37) { minorApiLevel = 1 }
    }

    defaultConfig {
        applicationId = "io.github.abnormisdictum.maildaemon"
        minSdk = 26
        targetSdk = 36
        versionCode = (System.getenv("MD_VERSION_CODE") ?: "1").toInt()
        versionName = System.getenv("MD_VERSION_NAME") ?: "0.1.0-dev"
        testInstrumentationRunner = "androidx.test.runner.AndroidJUnitRunner"
    }

    signingConfigs {
        // A fixed debug key, kept in the repository (it protects nothing), so
        // that every build's debug APK installs as an update of the last one.
        // Android's default debug key is made anew on each CI machine, and an
        // APK signed with another key cannot replace the installed app.
        getByName("debug") {
            storeFile = file("debug.keystore")
            storePassword = "android"
            keyAlias = "androiddebugkey"
            keyPassword = "android"
        }
        if (storeFilePath != null) {
            create("release") {
                storeFile = file(storeFilePath)
                storePassword = signingValue("MD_KEYSTORE_PASSWORD", "storePassword")
                keyAlias = signingValue("MD_KEY_ALIAS", "keyAlias")
                keyPassword = signingValue("MD_KEY_PASSWORD", "keyPassword")
            }
        }
    }

    buildTypes {
        release {
            isMinifyEnabled = true
            isShrinkResources = true
            proguardFiles(getDefaultProguardFile("proguard-android-optimize.txt"), "proguard-rules.pro")
            signingConfig = signingConfigs.findByName("release")
        }
        debug {
            applicationIdSuffix = ".debug"
            versionNameSuffix = "-debug"
        }
    }

    compileOptions {
        sourceCompatibility = JavaVersion.VERSION_17
        targetCompatibility = JavaVersion.VERSION_17
    }
    buildFeatures {
        compose = true
        buildConfig = true
    }
    packaging {
        resources.excludes += "/META-INF/{AL2.0,LGPL2.1}"
    }
    lint {
        abortOnError = true
        warningsAsErrors = false
        checkReleaseBuilds = true
    }
}

configurations.configureEach {
    // Tink (which the UnifiedPush connector uses to decrypt Web Push
    // messages) can download Google's public keys through google-http-client.
    // That code is never used, so the library is left out of the app.
    exclude(group = "com.google.http-client")
}

// The app talks to the MailDaemon server only. It must not contain Google
// Play services, Firebase, crash reporters or other libraries that talk to
// outside servers: the build fails if one comes in through a dependency.
val checkDependencies by tasks.registering {
    description = "Fails if a library that talks to outside services is packaged."
    val resolved = listOf("debugRuntimeClasspath", "releaseRuntimeClasspath").map { name ->
        configurations.named(name).flatMap { it.incoming.artifacts.resolvedArtifacts }
    }
    doLast {
        val forbidden = listOf(
            "com.google.android.gms", "com.google.firebase", "com.google.android.play", "com.google.android.datatransport",
            "com.google.mlkit", "com.google.http-client", "com.google.api-client", "com.google.android.libraries",
            "io.sentry", "com.bugsnag", "com.crashlytics", "com.microsoft.appcenter", "com.onesignal", "io.branch",
        )
        val modules = resolved.flatMap { p -> p.get() }.mapNotNull {
            (it.id.componentIdentifier as? org.gradle.api.artifacts.component.ModuleComponentIdentifier)?.let { m -> "${m.group}:${m.module}" }
        }.toSortedSet()
        val bad = modules.filter { m -> forbidden.any { f -> m.startsWith("$f:") || m.startsWith("$f.") } }
        if (bad.isNotEmpty()) throw GradleException("Libraries that talk to outside services must not be packaged: $bad")
        println("Checked ${modules.size} packaged libraries: none talks to outside services.")
    }
}
tasks.named("preBuild") { dependsOn(checkDependencies) }

dependencies {
    implementation(libs.androidx.core.ktx)
    implementation(libs.androidx.activity.compose)
    implementation(libs.androidx.lifecycle.viewmodel.compose)
    implementation(libs.androidx.lifecycle.runtime.compose)
    implementation(libs.androidx.browser)
    implementation(platform(libs.compose.bom))
    implementation(libs.compose.ui)
    implementation(libs.compose.ui.tooling.preview)
    implementation(libs.compose.material3)
    implementation(libs.compose.material.icons)
    implementation(libs.okhttp)
    implementation(libs.kotlinx.serialization.json)
    implementation(libs.kotlinx.coroutines.android)
    implementation(libs.unifiedpush.connector)

    testImplementation(libs.junit)

    androidTestImplementation(platform(libs.compose.bom))
    androidTestImplementation(libs.androidx.test.runner)
    androidTestImplementation(libs.androidx.test.junit)
    androidTestImplementation(libs.compose.ui.test.junit4)
    androidTestImplementation(libs.mockwebserver)
}
