plugins {
    alias(libs.plugins.android.application)
    alias(libs.plugins.kotlin.android)
    alias(libs.plugins.kotlin.compose)
    alias(libs.plugins.kotlin.serialization)
}

// Wear OS companion. It deliberately shares the phone app's
// applicationId and signing key: the Wearable Data Layer only
// delivers data between apps with the same package name signed by
// the same key, so Settings -> "Send to watch" on the phone can
// hand the server address + token to this app. It is also
// standalone (manual server/token entry on the watch), so it works
// without the phone app once configured. See android/wear/README.md.
android {
    namespace = "com.agentic.inventory.wear"
    compileSdk = 35

    defaultConfig {
        applicationId = "com.agentic.inventory"
        // Wear OS 3 (API 30) is the first release with Tiles,
        // complications data sources and Compose for Wear OS as
        // used here; older Wear OS 2 watches are not supported.
        minSdk = 30
        targetSdk = 35
        // Same version env contract as :app (release pipeline
        // overrides from the git tag).
        versionCode = System.getenv("AGENTIC_VERSION_CODE")?.toIntOrNull() ?: 1
        versionName = System.getenv("AGENTIC_VERSION_NAME")?.takeIf { it.isNotBlank() } ?: "0.1.0"
        vectorDrawables { useSupportLibrary = true }
    }

    // Release signing from the environment only, exactly like :app:
    // the same CI secrets sign both APKs (required for the Data
    // Layer pairing above). Without them the release build is
    // unsigned, as on the phone module.
    val keystorePath = System.getenv("ANDROID_KEYSTORE_PATH")
    signingConfigs {
        if (!keystorePath.isNullOrBlank()) {
            create("release") {
                storeFile = file(keystorePath)
                storePassword = System.getenv("ANDROID_KEYSTORE_PASSWORD")
                keyAlias = System.getenv("ANDROID_KEY_ALIAS") ?: "agentic"
                keyPassword = System.getenv("ANDROID_KEY_PASSWORD")
                    ?: System.getenv("ANDROID_KEYSTORE_PASSWORD")
            }
        }
    }

    buildTypes {
        release {
            if (!keystorePath.isNullOrBlank()) {
                signingConfig = signingConfigs.getByName("release")
            }
            isMinifyEnabled = true
            isShrinkResources = true
            proguardFiles(
                getDefaultProguardFile("proguard-android-optimize.txt"),
                "proguard-rules.pro",
            )
        }
    }
    compileOptions {
        sourceCompatibility = JavaVersion.VERSION_17
        targetCompatibility = JavaVersion.VERSION_17
    }
    kotlinOptions { jvmTarget = "17" }
    buildFeatures { compose = true }
    lint {
        abortOnError = true
        checkReleaseBuilds = true
    }
    packaging {
        resources { excludes += "/META-INF/{AL2.0,LGPL2.1}" }
    }
}

dependencies {
    implementation(libs.androidx.core.ktx)
    implementation(libs.androidx.activity.compose)
    implementation(libs.androidx.lifecycle.runtime.compose)

    implementation(platform(libs.androidx.compose.bom))
    implementation(libs.androidx.compose.ui)
    implementation(libs.androidx.compose.ui.graphics)
    // Compose for Wear OS (Material 2-era wear components:
    // ScalingLazyColumn, Chip, Scaffold/TimeText/PositionIndicator).
    implementation(libs.androidx.wear.compose.material)
    implementation(libs.androidx.wear.compose.foundation)

    implementation(libs.androidx.datastore.preferences)
    // Networking is HttpURLConnection + kotlinx.serialization (see
    // WearApi.kt): a glance client does not need Retrofit/OkHttp,
    // and the token/redirect/cleartext rules are enforced there.
    implementation(libs.kotlinx.serialization.json)
    implementation(libs.kotlinx.coroutines.android)

    // Tile + watch-face complication (glance surfaces).
    implementation(libs.androidx.wear.tiles)
    implementation(libs.androidx.wear.protolayout)
    implementation(libs.androidx.wear.complications)

    // Periodic loan-due checks / reminders.
    implementation(libs.androidx.work.runtime.ktx)

    // Wearable Data Layer: receive server settings sent from the
    // phone app (explicit user action there; manual entry here is
    // always available as the fallback).
    implementation(libs.play.services.wearable)

    testImplementation(libs.junit)
    testImplementation(libs.kotlinx.coroutines.test)
}

// Same dependency-locking policy as :app; regenerate with
// ./gradlew --write-locks after intentional dependency changes.
dependencyLocking {
    lockAllConfigurations()
}
