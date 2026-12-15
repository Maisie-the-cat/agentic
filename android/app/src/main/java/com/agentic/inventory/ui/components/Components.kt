package com.agentic.inventory.ui.components

import androidx.compose.foundation.background
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.Spacer
import androidx.compose.foundation.layout.aspectRatio
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.height
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.size
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.material.icons.Icons
import androidx.compose.material.icons.automirrored.filled.MenuBook
import androidx.compose.material.icons.filled.CloudOff
import androidx.compose.material.icons.filled.Handshake
import androidx.compose.material.icons.filled.Movie
import androidx.compose.material.icons.filled.MusicNote
import androidx.compose.material.icons.filled.SportsEsports
import androidx.compose.material.icons.filled.Star
import androidx.compose.material3.AssistChip
import androidx.compose.material3.AssistChipDefaults
import androidx.compose.material3.Card
import androidx.compose.material3.CardDefaults
import androidx.compose.material3.Icon
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.Text
import androidx.compose.runtime.Composable
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.draw.clip
import androidx.compose.ui.graphics.Color
import androidx.compose.ui.graphics.vector.ImageVector
import androidx.compose.ui.layout.ContentScale
import androidx.compose.ui.platform.LocalContext
import androidx.compose.ui.semantics.contentDescription
import androidx.compose.ui.semantics.semantics
import androidx.compose.ui.text.style.TextOverflow
import androidx.compose.ui.unit.dp
import coil.compose.AsyncImage
import coil.request.ImageRequest
import com.agentic.inventory.data.dto.ItemDto
import com.agentic.inventory.ui.theme.Spacing
import com.agentic.inventory.ui.theme.parseCategoryColor

/** Icon guess from category/format text; falls back to a book. */
fun iconForItem(item: ItemDto): ImageVector {
    val hay = listOfNotNull(item.categoryName, item.format, item.platform)
        .joinToString(" ").lowercase()
    return when {
        listOf("dvd", "blu-ray", "bluray", "film", "movie", "video").any { hay.contains(it) } ->
            Icons.Filled.Movie
        listOf("game", "xbox", "playstation", "nintendo", "switch", "steam").any { hay.contains(it) } ->
            Icons.Filled.SportsEsports
        listOf("music", "cd", "vinyl", "album").any { hay.contains(it) } ->
            Icons.Filled.MusicNote
        else -> Icons.AutoMirrored.Filled.MenuBook
    }
}

@Composable
fun ItemPhoto(
    photoUrl: String?,
    item: ItemDto,
    modifier: Modifier = Modifier,
    contentDescription: String? = "Cover photo of ${item.title}",
) {
    val accent = parseCategoryColor(null) ?: MaterialTheme.colorScheme.primaryContainer
    Box(
        modifier = modifier
            .clip(RoundedCornerShape(16.dp))
            .background(accent.copy(alpha = 0.55f)),
        contentAlignment = Alignment.Center,
    ) {
        if (photoUrl != null) {
            AsyncImage(
                model = ImageRequest.Builder(LocalContext.current)
                    .data(photoUrl)
                    .crossfade(true)
                    .build(),
                contentDescription = contentDescription,
                contentScale = ContentScale.Crop,
                modifier = Modifier.fillMaxSize(),
            )
        } else {
            Column(horizontalAlignment = Alignment.CenterHorizontally) {
                Icon(
                    imageVector = iconForItem(item),
                    contentDescription = null,
                    tint = MaterialTheme.colorScheme.onPrimaryContainer,
                    modifier = Modifier.size(44.dp),
                )
                Spacer(Modifier.height(Spacing.sm))
                Text(
                    text = item.categoryName ?: item.format ?: "No photo yet",
                    style = MaterialTheme.typography.labelMedium,
                    color = MaterialTheme.colorScheme.onPrimaryContainer,
                    maxLines = 1,
                    overflow = TextOverflow.Ellipsis,
                    modifier = Modifier.padding(horizontal = Spacing.sm),
                )
            }
        }
    }
}

@Composable
fun RatingStars(rating: Int?, modifier: Modifier = Modifier) {
    if (rating == null || rating <= 0) return
    Row(
        modifier = modifier.semantics { contentDescription = "Rated $rating out of 5" },
        horizontalArrangement = Arrangement.spacedBy(2.dp),
    ) {
        repeat(rating.coerceIn(0, 5)) {
            Icon(
                Icons.Filled.Star,
                contentDescription = null,
                tint = MaterialTheme.colorScheme.tertiary,
                modifier = Modifier.size(16.dp),
            )
        }
    }
}

@Composable
fun LoanBadge(borrower: String, modifier: Modifier = Modifier) {
    AssistChip(
        onClick = {},
        enabled = false,
        modifier = modifier,
        leadingIcon = {
            Icon(Icons.Filled.Handshake, contentDescription = null, modifier = Modifier.size(16.dp))
        },
        label = { Text("On loan to $borrower", maxLines = 1, overflow = TextOverflow.Ellipsis) },
        colors = AssistChipDefaults.assistChipColors(
            disabledContainerColor = MaterialTheme.colorScheme.tertiaryContainer,
            disabledLabelColor = MaterialTheme.colorScheme.onTertiaryContainer,
            disabledLeadingIconContentColor = MaterialTheme.colorScheme.onTertiaryContainer,
        ),
    )
}

@Composable
fun CategoryChip(name: String?, colorHex: String?) {
    if (name.isNullOrBlank()) return
    val accent = parseCategoryColor(colorHex)
    AssistChip(
        onClick = {},
        enabled = false,
        label = { Text(name, maxLines = 1) },
        leadingIcon = {
            Box(
                Modifier
                    .size(10.dp)
                    .clip(RoundedCornerShape(5.dp))
                    .background(accent ?: MaterialTheme.colorScheme.secondary)
            )
        },
        colors = AssistChipDefaults.assistChipColors(
            disabledContainerColor = MaterialTheme.colorScheme.surfaceVariant,
            disabledLabelColor = MaterialTheme.colorScheme.onSurfaceVariant,
        ),
    )
}

/** Grid card: cover, title, creator, category accent stripe, loan badge. */
@Composable
fun ItemGridCard(
    item: ItemDto,
    photoUrl: String?,
    categoryColorHex: String?,
    onClick: () -> Unit,
    modifier: Modifier = Modifier,
) {
    Card(
        onClick = onClick,
        modifier = modifier.semantics {
            contentDescription = buildString {
                append(item.title)
                item.creator?.let { append(" by $it") }
                item.categoryName?.let { append(", $it") }
                item.activeLoan?.let { append(", on loan to ${it.borrower}") }
            }
        },
        shape = RoundedCornerShape(20.dp),
        colors = CardDefaults.cardColors(containerColor = MaterialTheme.colorScheme.surface),
        elevation = CardDefaults.cardElevation(defaultElevation = 2.dp),
    ) {
        Column {
            Box {
                ItemPhoto(
                    photoUrl = photoUrl,
                    item = item,
                    modifier = Modifier
                        .fillMaxWidth()
                        .aspectRatio(0.85f),
                )
                // Category colour accent along the cover's bottom edge.
                Box(
                    Modifier
                        .align(Alignment.BottomStart)
                        .fillMaxWidth()
                        .height(5.dp)
                        .background(
                            parseCategoryColor(categoryColorHex)
                                ?: MaterialTheme.colorScheme.secondary
                        )
                )
            }
            Column(Modifier.padding(Spacing.md)) {
                Text(
                    item.title,
                    style = MaterialTheme.typography.titleMedium,
                    maxLines = 2,
                    overflow = TextOverflow.Ellipsis,
                )
                item.creator?.takeIf { it.isNotBlank() }?.let {
                    Text(
                        it,
                        style = MaterialTheme.typography.bodyMedium,
                        color = MaterialTheme.colorScheme.onSurfaceVariant,
                        maxLines = 1,
                        overflow = TextOverflow.Ellipsis,
                    )
                }
                Spacer(Modifier.height(Spacing.xs))
                RatingStars(item.rating)
                item.activeLoan?.let {
                    Spacer(Modifier.height(Spacing.sm))
                    LoanBadge(it.borrower)
                }
            }
        }
    }
}

/** List row variant of the item card. */
@Composable
fun ItemListCard(
    item: ItemDto,
    photoUrl: String?,
    categoryColorHex: String?,
    onClick: () -> Unit,
    modifier: Modifier = Modifier,
) {
    Card(
        onClick = onClick,
        modifier = modifier.fillMaxWidth(),
        shape = RoundedCornerShape(20.dp),
        colors = CardDefaults.cardColors(containerColor = MaterialTheme.colorScheme.surface),
        elevation = CardDefaults.cardElevation(defaultElevation = 2.dp),
    ) {
        Row(Modifier.padding(Spacing.md), verticalAlignment = Alignment.CenterVertically) {
            ItemPhoto(
                photoUrl = photoUrl,
                item = item,
                modifier = Modifier.size(width = 64.dp, height = 80.dp),
            )
            Column(
                Modifier
                    .weight(1f)
                    .padding(start = Spacing.lg)
            ) {
                Text(
                    item.title,
                    style = MaterialTheme.typography.titleMedium,
                    maxLines = 2,
                    overflow = TextOverflow.Ellipsis,
                )
                val sub = listOfNotNull(
                    item.creator?.takeIf { it.isNotBlank() },
                    item.categoryName,
                    item.locationName,
                ).joinToString(" · ")
                if (sub.isNotEmpty()) {
                    Text(
                        sub,
                        style = MaterialTheme.typography.bodyMedium,
                        color = MaterialTheme.colorScheme.onSurfaceVariant,
                        maxLines = 1,
                        overflow = TextOverflow.Ellipsis,
                    )
                }
                RatingStars(item.rating, Modifier.padding(top = Spacing.xs))
                item.activeLoan?.let { LoanBadge(it.borrower, Modifier.padding(top = Spacing.sm)) }
            }
            Box(
                Modifier
                    .size(width = 5.dp, height = 64.dp)
                    .clip(RoundedCornerShape(3.dp))
                    .background(
                        parseCategoryColor(categoryColorHex)
                            ?: MaterialTheme.colorScheme.secondary
                    )
            )
        }
    }
}

@Composable
fun OfflineBanner(modifier: Modifier = Modifier) {
    Row(
        modifier = modifier
            .fillMaxWidth()
            .clip(RoundedCornerShape(16.dp))
            .background(MaterialTheme.colorScheme.tertiaryContainer)
            .padding(horizontal = Spacing.lg, vertical = Spacing.md)
            .semantics {
                contentDescription =
                    "Offline. Showing the last synced library. Changes need a connection."
            },
        verticalAlignment = Alignment.CenterVertically,
    ) {
        Icon(
            Icons.Filled.CloudOff,
            contentDescription = null,
            tint = MaterialTheme.colorScheme.onTertiaryContainer,
        )
        Text(
            "Offline — showing your last synced library. Changes need a connection.",
            style = MaterialTheme.typography.bodyMedium,
            color = MaterialTheme.colorScheme.onTertiaryContainer,
            modifier = Modifier.padding(start = Spacing.md),
        )
    }
}

@Composable
fun EmptyState(title: String, body: String, modifier: Modifier = Modifier) {
    Column(
        modifier = modifier
            .fillMaxWidth()
            .padding(Spacing.xl),
        horizontalAlignment = Alignment.CenterHorizontally,
    ) {
        Icon(
            Icons.AutoMirrored.Filled.MenuBook,
            contentDescription = null,
            tint = MaterialTheme.colorScheme.onSurfaceVariant,
            modifier = Modifier.size(56.dp),
        )
        Spacer(Modifier.height(Spacing.lg))
        Text(title, style = MaterialTheme.typography.titleLarge)
        Spacer(Modifier.height(Spacing.sm))
        Text(
            body,
            style = MaterialTheme.typography.bodyLarge,
            color = MaterialTheme.colorScheme.onSurfaceVariant,
        )
    }
}

@Composable
fun SectionTitle(text: String, modifier: Modifier = Modifier) {
    Text(
        text,
        style = MaterialTheme.typography.titleLarge,
        modifier = modifier.padding(top = Spacing.xl, bottom = Spacing.md),
    )
}

@Composable
fun MetaRow(label: String, value: String?) {
    if (value.isNullOrBlank()) return
    Row(
        Modifier
            .fillMaxWidth()
            .padding(vertical = 6.dp)
    ) {
        Text(
            label,
            style = MaterialTheme.typography.labelLarge,
            color = MaterialTheme.colorScheme.onSurfaceVariant,
            modifier = Modifier.weight(0.38f),
        )
        Text(
            value,
            style = MaterialTheme.typography.bodyLarge,
            modifier = Modifier.weight(0.62f),
        )
    }
}

/** Colour swatch choices offered when creating a category. */
val CategoryColorChoices: List<Pair<String, Color>> = listOf(
    "Teal" to Color(0xFF175E63),
    "Sage" to Color(0xFF7FA88F),
    "Amber" to Color(0xFFC98F4E),
    "Clay" to Color(0xFFB5654D),
    "Plum" to Color(0xFF7A5C7E),
    "Slate" to Color(0xFF5C6B7A),
    "Olive" to Color(0xFF8A8F4D),
    "Rose" to Color(0xFFB56B7A),
)

fun colorToHex(color: Color): String {
    val argb = (color.alpha * 255).toInt() shl 24 or
        ((color.red * 255).toInt() shl 16) or
        ((color.green * 255).toInt() shl 8) or
        (color.blue * 255).toInt()
    return String.format("#%06X", argb and 0xFFFFFF)
}
