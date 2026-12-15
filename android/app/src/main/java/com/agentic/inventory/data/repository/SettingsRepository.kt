package com.agentic.inventory.data.repository

import android.content.Context
import androidx.datastore.preferences.core.booleanPreferencesKey
import androidx.datastore.preferences.core.edit
import androidx.datastore.preferences.core.stringPreferencesKey
import androidx.datastore.preferences.preferencesDataStore
import com.agentic.inventory.data.api.ServerSettings
import kotlinx.coroutines.flow.Flow
import kotlinx.coroutines.flow.first
import kotlinx.coroutines.flow.map

private val Context.dataStore by preferencesDataStore(name = "settings")

/**
 * Server URL, Bearer token and theme choice in DataStore Preferences.
 *
 * Note: the token is stored in app-private storage but not encrypted.
 * Android's per-app sandbox protects it from other apps on a non-rooted
 * device; EncryptedSharedPreferences/Keystore wrapping is a documented
 * roadmap item (see android/README.md).
 */
class SettingsRepository(private val context: Context) {

    private object Keys {
        val BASE_URL = stringPreferencesKey("server_base_url")
        val TOKEN = stringPreferencesKey("server_token")
        val DARK_THEME = booleanPreferencesKey("dark_theme")
        val HAS_DARK_THEME = booleanPreferencesKey("has_dark_theme")
    }

    val settings: Flow<ServerSettings> = context.dataStore.data.map { prefs ->
        ServerSettings(
            baseUrl = prefs[Keys.BASE_URL] ?: "",
            token = prefs[Keys.TOKEN] ?: "",
            darkTheme = if (prefs[Keys.HAS_DARK_THEME] == true) prefs[Keys.DARK_THEME] else null,
        )
    }

    suspend fun current(): ServerSettings = settings.first()

    suspend fun saveServer(baseUrl: String, token: String) {
        context.dataStore.edit { prefs ->
            prefs[Keys.BASE_URL] = baseUrl.trim()
            prefs[Keys.TOKEN] = token.trim()
        }
    }

    suspend fun saveDarkTheme(dark: Boolean?) {
        context.dataStore.edit { prefs ->
            if (dark == null) {
                prefs[Keys.HAS_DARK_THEME] = false
                prefs.remove(Keys.DARK_THEME)
            } else {
                prefs[Keys.HAS_DARK_THEME] = true
                prefs[Keys.DARK_THEME] = dark
            }
        }
    }
}
