// Cloudflare Email Worker: mengubah email masuk menjadi JSON untuk /inbound/email.
import PostalMime from "postal-mime";

const strip = (html) =>
  html
    .replace(/<(style|script|head)[\s\S]*?<\/\1>/gi, " ")
    .replace(/<br\s*\/?>|<\/(p|div|tr|li|h\d)>/gi, "\n")
    .replace(/<[^>]+>/g, " ")
    .replace(/&nbsp;/g, " ")
    .replace(/&amp;/g, "&")
    .replace(/[ \t]+/g, " ")
    .replace(/\n\s*\n+/g, "\n");

export default {
  async email(message, env) {
    if (message.rawSize > 10 * 1024 * 1024) {
      message.setReject("Email terlalu besar");
      return;
    }
    const mail = await PostalMime.parse(message.raw);
    const res = await fetch(env.WEBHOOK_URL, {
      method: "POST",
      headers: { "Content-Type": "application/json", Authorization: `Bearer ${env.WEBHOOK_SECRET}` },
      body: JSON.stringify({
        to: message.to,
        from: mail.from?.address ?? message.from,
        subject: mail.subject ?? "",
        text: (mail.text?.trim() || strip(mail.html ?? "")).slice(0, 20000),
        messageId: mail.messageId ?? crypto.randomUUID(),
      }),
    });
    if (res.status === 404) message.setReject("Alamat tidak dikenal");
    // Galat server dilempar agar pengirim mencoba lagi; batas harian dibuang diam-diam.
    else if (res.status >= 500) throw new Error(`webhook ${res.status}`);
  },
};
