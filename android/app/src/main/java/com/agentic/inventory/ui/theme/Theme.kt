package com.agentic.inventory.ui.theme

import androidx.compose.foundation.isSystemInDarkTheme
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.Typography
import androidx.compose.material3.darkColorScheme
import androidx.compose.material3.lightColorScheme
import androidx.compose.runtime.Composable
import androidx.compose.ui.graphics.Color
import androidx.compose.ui.text.TextStyle
import androidx.compose.ui.text.font.FontFamily
import androidx.compose.ui.text.font.FontWeight
import androidx.compose.ui.unit.dp
import androidx.compose.ui.unit.sp

/**
 * Design tokens — "calm shelf" palette.
 *
 * Light: warm cream background (#F7F2E9), deep teal primary (#175E63),
 * sage secondary (#7FA88F), warm amber accent (#C98F4E) used sparingly for
 * ratings/highlights. Cards are a slightly lighter cream-white so covers
 * sit on a shelf-like surface.
 *
 * Dark: true-dark warm charcoal-teal (#101613 background, not pure black —
 * softer contrast for long browsing), muted teal primary, cream text.
 *
 * Type: system sans (no bundled font, keeps APK small), large readable scale
 * — body 17sp, titles 22–30sp — with generous line height. Spacing scale:
 * 4/8/12/16/24/32dp. Corner radius: cards 20dp, chips full, sheets 28dp.
 * Touch targets: minimum 48dp everywhere (Material defaults respected).
 */
object Palette {
    val Cream = Color(0xFFF7F2E9)
    val CreamCard = Color(0xFFFFFCF5)
    val CreamMuted = Color(0xFFECE3D2)
    val Ink = Color(0xFF22302C)
    val InkMuted = Color(0xFF5C6B64)
    val Teal = Color(0xFF175E63)
    val TealDeep = Color(0xFF0F4448)
    val Sage = Color(0xFF7FA88F)
    val SageContainer = Color(0xFFDCE9DE)
    val Amber = Color(0xFFC98F4E)
    val AmberContainer = Color(0xFFF3E3CB)
    val ErrorLight = Color(0xFF9C3B32)

    val DarkBackground = Color(0xFF101613)
    val DarkSurface = Color(0xFF182019)
    val DarkCard = Color(0xFF1D2820)
    val DarkMuted = Color(0xFF26332A)
    val CreamText = Color(0xFFF0EAD9)
    val CreamTextMuted = Color(0xFFB9C2B2)
    val TealDark = Color(0xFF7FC4C2)
    val SageDark = Color(0xFFA8CBB2)
    val AmberDark = Color(0xFFE3B87C)
    val ErrorDark = Color(0xFFF0A49B)
}

object Spacing {
    val xs = 4.dp
    val sm = 8.dp
    val md = 12.dp
    val lg = 16.dp
    val xl = 24.dp
    val xxl = 32.dp
}

private val LightColors = lightColorScheme(
    primary = Palette.Teal,
    onPrimary = Color.White,
    primaryContainer = Palette.SageContainer,
    onPrimaryContainer = Palette.TealDeep,
    secondary = Palette.Sage,
    onSecondary = Color.White,
    secondaryContainer = Palette.SageContainer,
    onSecondaryContainer = Palette.Ink,
    tertiary = Palette.Amber,
    onTertiary = Color.White,
    tertiaryContainer = Palette.AmberContainer,
    onTertiaryContainer = Palette.Ink,
    background = Palette.Cream,
    onBackground = Palette.Ink,
    surface = Palette.CreamCard,
    onSurface = Palette.Ink,
    surfaceVariant = Palette.CreamMuted,
    onSurfaceVariant = Palette.InkMuted,
    outline = Color(0xFFC9BFA9),
    outlineVariant = Color(0xFFE2D8C3),
    error = Palette.ErrorLight,
    onError = Color.White,
)

private val DarkColors = darkColorScheme(
    primary = Palette.TealDark,
    onPrimary = Color(0xFF0B2E30),
    primaryContainer = Color(0xFF1E4442),
    onPrimaryContainer = Color(0xFFCDEAE7),
    secondary = Palette.SageDark,
    onSecondary = Color(0xFF18301F),
    secondaryContainer = Color(0xFF2A4030),
    onSecondaryContainer = Color(0xFFDCE9DE),
    tertiary = Palette.AmberDark,
    onTertiary = Color(0xFF3A2A10),
    tertiaryContainer = Color(0xFF4A3820),
    onTertiaryContainer = Color(0xFFF3E3CB),
    background = Palette.DarkBackground,
    onBackground = Palette.CreamText,
    surface = Palette.DarkSurface,
    onSurface = Palette.CreamText,
    surfaceVariant = Palette.DarkMuted,
    onSurfaceVariant = Palette.CreamTextMuted,
    outline = Color(0xFF43534A),
    outlineVariant = Color(0xFF2C3A30),
    error = Palette.ErrorDark,
    onError = Color(0xFF4A1712),
)

/** Large, readable type scale for shelf-browsing at arm's length. */
private val AppTypography = Typography(
    displaySmall = TextStyle(
        fontFamily = FontFamily.SansSerif, fontWeight = FontWeight.Bold,
        fontSize = 34.sp, lineHeight = 40.sp,
    ),
    headlineMedium = TextStyle(
        fontFamily = FontFamily.SansSerif, fontWeight = FontWeight.Bold,
        fontSize = 28.sp, lineHeight = 34.sp,
    ),
    headlineSmall = TextStyle(
        fontFamily = FontFamily.SansSerif, fontWeight = FontWeight.SemiBold,
        fontSize = 24.sp, lineHeight = 30.sp,
    ),
    titleLarge = TextStyle(
        fontFamily = FontFamily.SansSerif, fontWeight = FontWeight.SemiBold,
        fontSize = 22.sp, lineHeight = 28.sp,
    ),
    titleMedium = TextStyle(
        fontFamily = FontFamily.SansSerif, fontWeight = FontWeight.SemiBold,
        fontSize = 18.sp, lineHeight = 24.sp,
    ),
    titleSmall = TextStyle(
        fontFamily = FontFamily.SansSerif, fontWeight = FontWeight.SemiBold,
        fontSize = 16.sp, lineHeight = 22.sp,
    ),
    bodyLarge = TextStyle(
        fontFamily = FontFamily.SansSerif, fontWeight = FontWeight.Normal,
        fontSize = 17.sp, lineHeight = 25.sp,
    ),
    bodyMedium = TextStyle(
        fontFamily = FontFamily.SansSerif, fontWeight = FontWeight.Normal,
        fontSize = 15.sp, lineHeight = 22.sp,
    ),
    bodySmall = TextStyle(
        fontFamily = FontFamily.SansSerif, fontWeight = FontWeight.Normal,
        fontSize = 13.sp, lineHeight = 18.sp,
    ),
    labelLarge = TextStyle(
        fontFamily = FontFamily.SansSerif, fontWeight = FontWeight.SemiBold,
        fontSize = 15.sp, lineHeight = 20.sp,
    ),
    labelMedium = TextStyle(
        fontFamily = FontFamily.SansSerif, fontWeight = FontWeight.SemiBold,
        fontSize = 13.sp, lineHeight = 18.sp,
    ),
)

@Composable
fun InventoryTheme(
    darkTheme: Boolean = isSystemInDarkTheme(),
    content: @Composable () -> Unit,
) {
    MaterialTheme(
        colorScheme = if (darkTheme) DarkColors else LightColors,
        typography = AppTypography,
        content = content,
    )
}

/** Parse a category colour from the server ("#RRGGBB" / "RRGGBB"), else null. */
fun parseCategoryColor(raw: String?): Color? {
    if (raw.isNullOrBlank()) return null
    val hex = raw.trim().removePrefix("#")
    if (hex.length != 6 && hex.length != 8) return null
    val value = hex.toLongOrNull(16) ?: return null
    return if (hex.length == 6) Color(0xFF000000 or value) else Color(value)
}
