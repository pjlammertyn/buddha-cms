import { encode as encodeWebp } from '@jsquash/webp';
import resizeImage from '@jsquash/resize';

export interface ProcessedVariant {
  width: number;
  height: number;
  blob: Blob;
  filename: string;
}

export interface ProcessedImageResult {
  slug: string;
  hash8: string;
  folderSlug: string;
  base: string;
  originalWidth: number;
  originalHeight: number;
  widths: number[];
  variants: ProcessedVariant[];
}

export const RESPONSIVE_WIDTHS = [64, 200, 400, 768, 1000, 1920, 2560];

export function slugify(input: string): string {
  const s = input
    .toLowerCase()
    .trim()
    .replace(/_/g, '-')
    .replace(/\s+/g, '-')
    .replace(/[^a-z0-9-]+/g, '')
    .replace(/^-+|-+$/g, '');
  return s || 'image';
}

async function fileToImageData(file: File | Blob): Promise<{ imageData: ImageData; width: number; height: number }> {
  // Use createImageBitmap if available
  if (typeof createImageBitmap === 'function') {
    const bitmap = await createImageBitmap(file);
    const canvas = document.createElement('canvas');
    canvas.width = bitmap.width;
    canvas.height = bitmap.height;
    const ctx = canvas.getContext('2d');
    if (!ctx) {
      bitmap.close();
      throw new Error('Could not get 2D canvas context');
    }
    ctx.drawImage(bitmap, 0, 0);
    const imgData = ctx.getImageData(0, 0, bitmap.width, bitmap.height);
    bitmap.close();
    return { imageData: imgData, width: canvas.width, height: canvas.height };
  }

  // Fallback to Image element
  return new Promise((resolve, reject) => {
    const img = new Image();
    const url = URL.createObjectURL(file);
    img.onload = () => {
      URL.revokeObjectURL(url);
      const canvas = document.createElement('canvas');
      canvas.width = img.naturalWidth;
      canvas.height = img.naturalHeight;
      const ctx = canvas.getContext('2d');
      if (!ctx) {
        reject(new Error('Could not get 2D canvas context'));
        return;
      }
      ctx.drawImage(img, 0, 0);
      const imgData = ctx.getImageData(0, 0, canvas.width, canvas.height);
      resolve({ imageData: imgData, width: canvas.width, height: canvas.height });
    };
    img.onerror = () => {
      URL.revokeObjectURL(url);
      reject(new Error('Failed to load image for processing'));
    };
    img.src = url;
  });
}

async function computeSha256Hex8(buffer: ArrayBuffer): Promise<string> {
  const hashBuffer = await crypto.subtle.digest('SHA-256', buffer);
  const hashArray = Array.from(new Uint8Array(hashBuffer));
  const hex = hashArray.map((b) => b.toString(16).padStart(2, '0')).join('');
  return hex.slice(0, 8);
}

export async function processImageWasm(
  file: File,
  rawSlug?: string,
  onProgress?: (msg: string) => void
): Promise<ProcessedImageResult> {
  onProgress?.('Decoding image...');
  const rawBuffer = await file.arrayBuffer();
  const hash8 = await computeSha256Hex8(rawBuffer);
  const cleanSlug = slugify(rawSlug || file.name.replace(/\.[^.]+$/, ''));
  const folderSlug = `${cleanSlug}-${hash8}`;
  const base = `/static/uploads/${folderSlug}`;

  const { imageData, width, height } = await fileToImageData(file);

  // Target widths <= source width (avoid upscaling)
  let targetWidths = RESPONSIVE_WIDTHS.filter((w) => w <= width);
  if (targetWidths.length === 0) {
    targetWidths = [width];
  }

  const variants: ProcessedVariant[] = [];

  for (let i = 0; i < targetWidths.length; i++) {
    const targetW = targetWidths[i];
    const targetH = Math.max(1, Math.round((height * targetW) / width));
    onProgress?.(`Resizing & converting variant ${i + 1}/${targetWidths.length} (${targetW}w)...`);

    let variantImageData: ImageData;
    if (targetW === width && targetH === height) {
      variantImageData = imageData;
    } else {
      variantImageData = await resizeImage(imageData, {
        width: targetW,
        height: targetH,
      });
    }

    const webpBuffer = await encodeWebp(variantImageData, { quality: 82 });
    const blob = new Blob([webpBuffer], { type: 'image/webp' });

    variants.push({
      width: targetW,
      height: targetH,
      blob,
      filename: `${targetW}w.webp`,
    });
  }

  return {
    slug: cleanSlug,
    hash8,
    folderSlug,
    base,
    originalWidth: width,
    originalHeight: height,
    widths: targetWidths,
    variants,
  };
}
