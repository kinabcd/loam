// The types of dompurify, whose code (.mjs) and types (.d.mts) cannot share
// one paths entry in tsconfig.json.
declare module "dompurify" {
  export * from "dompurify-types";
  export { default } from "dompurify-types";
}
