plugins {
    alias(libs.plugins.android.application)
    alias(libs.plugins.kotlin.android)
    alias(libs.plugins.kotlin.compose)
    alias(libs.plugins.kotlin.serialization)
    alias(libs.plugins.ksp)
}

android {
    namespace = "com.agentic.inventory"
    compileSdk = 35

    defaultConfig {
        applicationId = "com.agentic.inventory"
        minSdk = 26
        targetSdk = 35
        // Release pipeline overrides these from the git tag
        // (AGENTIC_VERSION_NAME / AGENTIC_VERSION_CODE); local and
        // CI builds keep the defaults.
        versionCode = System.getenv("AGENTIC_VERSION_CODE")?.toIntOrNull() ?: 1
        versionName = System.getenv("AGENTIC_VERSION_NAME")?.takeIf { it.isNotBlank() } ?: "0.1.0"
        vectorDrawables { useSupportLibrary = true }
        // Bundled ML Kit ships a native barcode model per ABI; x86/x86_64
        // (emulator-only) copies add ~12 MB to a sideloaded APK. ARM only:
        // use an ARM emulator image or remove this filter for x86 testing.
        ndk { abiFilters += listOf("arm64-v8a", "armeabi-v7a") }
    }

    // Release signing from the environment only (CI secrets, or a
    // local keystore.properties-free setup): the keystore and its
    // passwords are never committed. Without these variables the
    // release build is unsigned, as before.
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
            // R8 + resource shrinking: ML Kit makes an unshrunk APK
            // needlessly large.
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
        // Fail the build on lint errors; warnings are reported, not hidden.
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
    implementation(libs.androidx.lifecycle.viewmodel.compose)
    implementation(libs.androidx.lifecycle.runtime.compose)
    implementation(libs.androidx.navigation.compose)

    implementation(platform(libs.androidx.compose.bom))
    implementation(libs.androidx.compose.ui)
    implementation(libs.androidx.compose.ui.graphics)
    implementation(libs.androidx.compose.material3)
    implementation(libs.androidx.compose.material.icons.core)

    implementation(libs.androidx.room.runtime)
    implementation(libs.androidx.room.ktx)
    ksp(libs.androidx.room.compiler)

    implementation(libs.androidx.datastore.preferences)

    // Opt-in biometric app lock (BiometricPrompt with device-credential
    // fallback). The library's manifest declares USE_BIOMETRIC, so the
    // app manifest needs no extra permission entry.
    implementation(libs.androidx.biometric)
    // Theme.AppCompat parent for the pre-API-28 biometric dialog
    // (res/values/themes.xml); no AppCompatActivity is used.
    implementation(libs.androidx.appcompat)

    // Retrofit + OkHttp + kotlinx.serialization: small, well-maintained, and
    // the converter shares the same Json config as the DTOs/tests. (Ktor was
    // the alternative; Retrofit's interface style maps 1:1 onto the contract.)
    implementation(libs.retrofit)
    implementation(libs.okhttp)
    implementation(libs.kotlinx.serialization.json)
    implementation(libs.retrofit.kotlinx.serialization.converter)

    implementation(libs.coil.compose)

    implementation(libs.androidx.camera.core)
    implementation(libs.androidx.camera.camera2)
    implementation(libs.androidx.camera.lifecycle)
    implementation(libs.androidx.camera.view)
    implementation(libs.mlkit.barcode.scanning)

    implementation(libs.kotlinx.coroutines.android)

    // Wearable Data Layer: send saved server settings to the Wear OS
    // companion (android/wear) when the user taps "Send to watch" in
    // Settings. Same applicationId + signing key on both apps is
    // what makes Data Layer delivery work.
    implementation(libs.play.services.wearable)

    testImplementation(libs.junit)
    testImplementation(libs.kotlinx.coroutines.test)
}

// Dependency locking: gradle.lockfile pins every resolved version so
// builds are reproducible (Sonar S8569). Regenerate with
// ./gradlew --write-locks after intentional dependency changes.
dependencyLocking {
    lockAllConfigurations()
}
