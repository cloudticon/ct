// lib/web-service.ts, inside a package
export function webService(opts: { replicas?: number }) {
  if (opts.replicas !== undefined && typeof opts.replicas !== "number") {
    throw Object.assign(new Error("expected a number, got " + typeof opts.replicas), {
      code: "invalid-input",
      path: "replicas",
      hint: "pass an integer, e.g. replicas: 3",
    });
  }
  // ...
}
