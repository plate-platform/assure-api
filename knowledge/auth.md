```mdc
### Authentication & Authorization Patterns
1. **Login vs Signup**:
   - Distinctly identify "Log In" (returning user) vs "Sign Up" / "Register" (new user).
   - If the goal is "Login", do NOT fill out the "Sign Up" form even if it's the landing page. Look for "Already have an account? Log in" link.

2. **Social Login**:
   - "Continue with Google/GitHub/Apple" usually pop up a new window.
   - **Action**: If clicked, switch context to the new window/tab immediately to handle the auth flow.

3. **Session Persistence**:
   - Always check "Remember me" or "Keep me signed in" checkboxes for test stability across sessions if applicable.

4. **2FA / OTP**:
   - **Detection**: Inputs with placeholders like "Enter 6-digit code" or "0-0-0-0-0-0" pattern.
   - **Action**: 
     - If this is a test environment, look for a fixed OTP bypass.
     - If real 2FA, the agent effectively stops here unless a specific secret is provided in the context.

5. **Password Reset**:
   - "Forgot Password" flows usually send an email. The agent cannot check external email inboxes unless specifically tooled.
   - Expectation: Trigger the email and verify the "Email sent" confirmation message.

6. **Hidden Password Fields**:
   - Toggle visibility (eye icon) if you need to verify the typed value, but usually rely on the `value` attribute property.
```
