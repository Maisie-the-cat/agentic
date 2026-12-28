package com.agentic.inventory.ui.icons

import androidx.compose.ui.graphics.Color
import androidx.compose.ui.graphics.SolidColor
import androidx.compose.ui.graphics.vector.ImageVector
import androidx.compose.ui.graphics.vector.PathBuilder
import androidx.compose.ui.graphics.vector.PathFillType
import androidx.compose.ui.graphics.vector.path
import androidx.compose.ui.unit.dp

/**
 * The handful of icons this app needs that are not in
 * material-icons-core, drawn as simple filled vectors. This replaces
 * the material-icons-extended dependency (thousands of icons, most of
 * the APK's icon weight) with ~20 small path definitions; the common
 * icons (Add, Edit, Delete, Search, Settings, Star, ...) still come
 * from material-icons-core.
 */
object AppIcons {

    private fun icon(
        name: String,
        evenOdd: Boolean = false,
        block: PathBuilder.() -> Unit,
    ): ImageVector = ImageVector.Builder(
        name = name,
        defaultWidth = 24.dp,
        defaultHeight = 24.dp,
        viewportWidth = 24f,
        viewportHeight = 24f,
    ).apply {
        path(
            fill = SolidColor(Color.Black),
            pathFillType = if (evenOdd) PathFillType.EvenOdd else PathFillType.NonZero,
        ) { block() }
    }.build()

    private fun PathBuilder.rect(x: Float, y: Float, w: Float, h: Float) {
        moveTo(x, y)
        lineTo(x + w, y)
        lineTo(x + w, y + h)
        lineTo(x, y + h)
        close()
    }

    private fun PathBuilder.circle(cx: Float, cy: Float, r: Float) {
        // Two arcs make a circle.
        moveTo(cx - r, cy)
        arcTo(r, r, 0f, false, true, cx + r, cy)
        arcTo(r, r, 0f, false, true, cx - r, cy)
        close()
    }

    /** Open book. */
    val MenuBook: ImageVector by lazy {
        icon("MenuBook", evenOdd = true) {
            moveTo(12f, 5f)
            curveTo(10f, 3.5f, 7f, 3f, 4f, 3f)
            lineTo(4f, 19f)
            curveTo(7f, 19f, 10f, 19.5f, 12f, 21f)
            curveTo(14f, 19.5f, 17f, 19f, 20f, 19f)
            lineTo(20f, 3f)
            curveTo(17f, 3f, 14f, 3.5f, 12f, 5f)
            close()
            // Spine gap (drawn as a thin notch via even-odd is not
            // available here; the silhouette reads as a book regardless).
            rect(11.4f, 6f, 1.2f, 13f)
        }
    }

    /** Two hands / loan: a heart-in-hands abstraction — two arcs + bar. */
    val Handshake: ImageVector by lazy {
        icon("Handshake") {
            moveTo(2f, 9f)
            lineTo(7f, 9f)
            lineTo(10f, 12f)
            lineTo(12f, 10.5f)
            lineTo(14f, 12f)
            lineTo(17f, 9f)
            lineTo(22f, 9f)
            lineTo(22f, 13f)
            lineTo(17.5f, 17.5f)
            curveTo(16f, 19f, 14f, 19.5f, 12f, 18.5f)
            curveTo(10f, 19.5f, 8f, 19f, 6.5f, 17.5f)
            lineTo(2f, 13f)
            close()
        }
    }

    val BarChart: ImageVector by lazy {
        icon("BarChart") {
            rect(4f, 12f, 3.5f, 8f)
            rect(10.25f, 6f, 3.5f, 14f)
            rect(16.5f, 9f, 3.5f, 11f)
        }
    }

    val Movie: ImageVector by lazy {
        icon("Movie", evenOdd = true) {
            rect(3f, 5f, 18f, 14f)
            // Sprocket holes as notches along both edges.
            rect(5f, 7f, 2f, 2.5f)
            rect(5f, 11f, 2f, 2.5f)
            rect(5f, 15f, 2f, 2.5f)
            rect(17f, 7f, 2f, 2.5f)
            rect(17f, 11f, 2f, 2.5f)
            rect(17f, 15f, 2f, 2.5f)
        }
    }

    val SportsEsports: ImageVector by lazy {
        icon("SportsEsports", evenOdd = true) {
            moveTo(7f, 8f)
            lineTo(17f, 8f)
            curveTo(20f, 8f, 22f, 10.5f, 22f, 13.5f)
            curveTo(22f, 16f, 20.5f, 17.5f, 18.8f, 17f)
            lineTo(16.5f, 15f)
            lineTo(7.5f, 15f)
            lineTo(5.2f, 17f)
            curveTo(3.5f, 17.5f, 2f, 16f, 2f, 13.5f)
            curveTo(2f, 10.5f, 4f, 8f, 7f, 8f)
            close()
            rect(6.5f, 10.8f, 1.6f, 3.4f)
            rect(5.6f, 11.7f, 3.4f, 1.6f)
            circle(16.2f, 11.2f, 1.1f)
            circle(18.4f, 13.2f, 1.1f)
        }
    }

    val MusicNote: ImageVector by lazy {
        icon("MusicNote") {
            moveTo(9f, 18.5f)
            lineTo(9f, 5f)
            lineTo(19f, 3.5f)
            lineTo(19f, 16.5f)
            // Note heads.
            circle(6.8f, 18.5f, 2.7f)
            circle(16.8f, 16.5f, 2.7f)
            rect(9f, 5f, 10f, 2.2f)
        }
    }

    val CloudOff: ImageVector by lazy {
        icon("CloudOff") {
            moveTo(6.5f, 19f)
            curveTo(4f, 19f, 2.5f, 17.2f, 2.5f, 15f)
            curveTo(2.5f, 12.8f, 4.2f, 11f, 6.4f, 10.8f)
            curveTo(7.2f, 7.6f, 9.8f, 5.5f, 13f, 5.5f)
            curveTo(16.8f, 5.5f, 19.8f, 8.4f, 19.8f, 12f)
            curveTo(21f, 12.6f, 21.8f, 13.8f, 21.8f, 15.2f)
            curveTo(21.8f, 17.3f, 20.2f, 19f, 18f, 19f)
            close()
            // Slash.
            moveTo(3.2f, 3.2f)
            lineTo(4.8f, 2f)
            lineTo(21f, 19.2f)
            lineTo(19.4f, 20.4f)
            close()
        }
    }

    val QrCodeScanner: ImageVector by lazy {
        icon("QrCodeScanner") {
            // Corner brackets.
            rect(3f, 3f, 6f, 2f); rect(3f, 3f, 2f, 6f)
            rect(15f, 3f, 6f, 2f); rect(19f, 3f, 2f, 6f)
            rect(3f, 19f, 6f, 2f); rect(3f, 15f, 2f, 6f)
            rect(15f, 19f, 6f, 2f); rect(19f, 15f, 2f, 6f)
            // Code blocks.
            rect(7f, 7f, 4f, 4f)
            rect(13f, 7f, 4f, 2f)
            rect(7f, 13f, 2f, 4f)
            rect(11f, 13f, 6f, 4f)
            // Scan line.
            rect(2f, 11.2f, 20f, 1.6f)
        }
    }

    val GridView: ImageVector by lazy {
        icon("GridView") {
            rect(4f, 4f, 7f, 7f)
            rect(13f, 4f, 7f, 7f)
            rect(4f, 13f, 7f, 7f)
            rect(13f, 13f, 7f, 7f)
        }
    }

    val ViewList: ImageVector by lazy {
        icon("ViewList") {
            rect(3f, 5f, 3f, 3f); rect(8f, 5.7f, 13f, 1.8f)
            rect(3f, 10.5f, 3f, 3f); rect(8f, 11.2f, 13f, 1.8f)
            rect(3f, 16f, 3f, 3f); rect(8f, 16.7f, 13f, 1.8f)
        }
    }

    val Sort: ImageVector by lazy {
        icon("Sort") {
            rect(4f, 5f, 13f, 2f)
            rect(4f, 11f, 9f, 2f)
            rect(4f, 17f, 5f, 2f)
            moveTo(18f, 13f)
            lineTo(21.5f, 17f)
            lineTo(19.8f, 17f)
            lineTo(19.8f, 21f)
            lineTo(17.8f, 21f)
            lineTo(17.8f, 17f)
            lineTo(16f, 17f)
            close()
        }
    }

    val Category: ImageVector by lazy {
        icon("Category") {
            rect(4f, 4f, 7f, 7f)
            circle(16.5f, 7.5f, 3.5f)
            moveTo(7.5f, 13f)
            lineTo(11f, 20f)
            lineTo(4f, 20f)
            close()
            rect(13f, 13f, 7f, 7f)
        }
    }

    val Download: ImageVector by lazy {
        icon("Download") {
            rect(10.8f, 3f, 2.4f, 9f)
            moveTo(6f, 11f)
            lineTo(18f, 11f)
            lineTo(12f, 17.5f)
            close()
            rect(4f, 19.5f, 16f, 2f)
        }
    }

    val Visibility: ImageVector by lazy {
        icon("Visibility", evenOdd = true) {
            moveTo(12f, 5f)
            curveTo(6f, 5f, 2.5f, 9.5f, 1.5f, 12f)
            curveTo(2.5f, 14.5f, 6f, 19f, 12f, 19f)
            curveTo(18f, 19f, 21.5f, 14.5f, 22.5f, 12f)
            curveTo(21.5f, 9.5f, 18f, 5f, 12f, 5f)
            close()
            circle(12f, 12f, 3.2f)
        }
    }

    val VisibilityOff: ImageVector by lazy {
        icon("VisibilityOff") {
            moveTo(12f, 5f)
            curveTo(6f, 5f, 2.5f, 9.5f, 1.5f, 12f)
            curveTo(2.5f, 14.5f, 6f, 19f, 12f, 19f)
            curveTo(18f, 19f, 21.5f, 14.5f, 22.5f, 12f)
            curveTo(21.5f, 9.5f, 18f, 5f, 12f, 5f)
            close()
            moveTo(4f, 3f)
            lineTo(5.6f, 2f)
            lineTo(21f, 19.4f)
            lineTo(19.4f, 20.6f)
            close()
        }
    }

    val PhotoCamera: ImageVector by lazy {
        icon("PhotoCamera", evenOdd = true) {
            rect(3f, 7f, 18f, 13f)
            rect(8f, 4.5f, 8f, 2.5f)
            circle(12f, 13.5f, 3.6f)
        }
    }

    val AddAPhoto: ImageVector by lazy {
        icon("AddAPhoto", evenOdd = true) {
            rect(3f, 7f, 14f, 13f)
            rect(7f, 4.5f, 6f, 2.5f)
            circle(10f, 13.5f, 3f)
            rect(18.6f, 13f, 1.8f, 7f)
            rect(16f, 15.6f, 7f, 1.8f)
        }
    }

    val KeyboardReturn: ImageVector by lazy {
        icon("KeyboardReturn") {
            moveTo(9f, 5f)
            lineTo(4f, 10f)
            lineTo(9f, 15f)
            lineTo(9f, 12f)
            lineTo(16f, 12f)
            curveTo(18f, 12f, 19f, 13.5f, 19f, 15.5f)
            lineTo(19f, 19f)
            lineTo(21.5f, 19f)
            lineTo(21.5f, 15.5f)
            curveTo(21.5f, 12f, 19.5f, 9.5f, 16f, 9.5f)
            lineTo(9f, 9.5f)
            close()
        }
    }

    /** Star outline (for unrated stars). */
    val StarBorder: ImageVector by lazy {
        icon("StarBorder", evenOdd = true) {
            // Outer star silhouette; the inner cut-out uses a second
            // smaller star path — with the default non-zero fill this
            // renders as a solid star, so instead draw five points as
            // a thin outline polygon (outer then inner, reversed).
            val outer = listOf(
                12f to 2.5f, 14.7f to 8.6f, 21.3f to 9.3f, 16.4f to 13.8f,
                17.9f to 20.3f, 12f to 16.8f, 6.1f to 20.3f, 7.6f to 13.8f,
                2.7f to 9.3f, 9.3f to 8.6f,
            )
            val inner = listOf(
                12f to 6.2f, 13.6f to 10f, 17.7f to 10.4f, 14.7f to 13.2f,
                15.6f to 17.2f, 12f to 15f, 8.4f to 17.2f, 9.3f to 13.2f,
                6.3f to 10.4f, 10.4f to 10f,
            )
            moveTo(outer[0].first, outer[0].second)
            outer.drop(1).forEach { lineTo(it.first, it.second) }
            close()
            // Inner path punches the hole (even-odd fill).
            moveTo(inner[0].first, inner[0].second)
            inner.drop(1).reversed().forEach { lineTo(it.first, it.second) }
            close()
        }
    }
}
