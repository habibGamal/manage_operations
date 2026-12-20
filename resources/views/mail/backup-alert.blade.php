<!DOCTYPE html>
<html lang="ar" dir="rtl">
<head>
    <meta charset="utf-8">
    <title>{{ $recovered ? 'تمت المعالجة' : 'تنبيه' }}: {{ $title }}</title>
</head>
<body dir="rtl" style="font-family: Tahoma, Arial, sans-serif; line-height: 1.8; color: #1f2937; direction: rtl; text-align: right;">
    <p>السلام عليكم ورحمة الله،</p>

    @if ($recovered)
        <p>تمت معالجة المشكلة التالية في النسخ الاحتياطي السحابي لمتجر <strong>{{ $shop }}</strong>.</p>
    @else
        <p>رُصدت مشكلة في النسخ الاحتياطي السحابي لمتجر <strong>{{ $shop }}</strong>.</p>
    @endif

    <p>
        <strong>المشكلة:</strong> {{ $title }}<br>
        @if ($detail)
            <strong>التفاصيل:</strong> {{ $detail }}<br>
        @endif
        <strong>منذ:</strong> {{ $since }} (بتوقيت القاهرة)<br>
        @if ($recovered && $resolvedAt)
            <strong>تمت المعالجة في:</strong> {{ $resolvedAt }} (بتوقيت القاهرة)<br>
        @endif
    </p>

    <p><a href="{{ $link }}">فتح صفحة المتجر</a></p>

    <p style="color: #6b7280; font-size: 12px;">رسالة آلية من نظام إدارة العمليات. لن تصلك رسالة أخرى عن هذه المشكلة قبل معالجتها.</p>
</body>
</html>
